package fs

import (
	"context"
	"fmt"
	"io"
	stdpath "path"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/internal/task"
	"github.com/OpenListTeam/OpenList/v4/internal/task_group"
	"github.com/OpenListTeam/OpenList/v4/internal/videothumb"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/tache"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
)

type taskType uint8

func (t taskType) String() string {
	switch t {
	case copy:
		return "copy"
	case move:
		return "move"
	case merge:
		return "merge"
	default:
		return "unknown"
	}
}

const (
	copy taskType = iota
	move
	merge
)

type FileTransferTask struct {
	TaskData
	TaskType taskType
	groupID  string
	// dedup 是本次复制请求共享的排重索引（仅复制时可能非空）。
	// 运行期共享，不参与持久化；恢复的任务没有索引，会正常复制。
	dedup *CopyDedup
	// thumbPending 表示本次复制视频时缩略图队列已满，复制成功后需要登记待补。
	thumbPending bool
}

func (t *FileTransferTask) GetName() string {
	return fmt.Sprintf("%s [%s](%s) to [%s](%s)", t.TaskType, t.SrcStorageMp, t.SrcActualPath, t.DstStorageMp, t.DstActualPath)
}

func (t *FileTransferTask) Run() error {
	if t.SrcStorage == nil {
		if srcStorage, _, err := op.GetStorageAndActualPath(t.SrcStorageMp); err == nil {
			t.SrcStorage = srcStorage
		} else {
			return err
		}
		if dstStorage, _, err := op.GetStorageAndActualPath(t.DstStorageMp); err == nil {
			t.DstStorage = dstStorage
		} else {
			return err
		}
	}

	t.ClearEndTime()
	t.SetStartTime(time.Now())
	defer func() { t.SetEndTime(time.Now()) }()
	// 每次真正执行（含自动重试）都重新计时，避免速度沿用上一轮的样本。
	t.ResetTransferStats()
	t.SetSkipped(false)
	return t.RunWithNextTaskCallback(func(nextTask *FileTransferTask) error {
		task_group.TransferCoordinator.AddTask(t.groupID, nil)
		if t.TaskType == copy || t.TaskType == merge {
			CopyTaskManager.Add(nextTask)
		} else {
			MoveTaskManager.Add(nextTask)
		}
		return nil
	})
}

func (t *FileTransferTask) OnSucceeded() {
	task_group.TransferCoordinator.Done(context.WithoutCancel(t.Ctx()), t.groupID, true)
}

// OnFailed 只在自动重试全部用尽（或错误不可重试）时被 tache 调用，
// 所以这里结算一次即可，重试期间组计数保持不变。
func (t *FileTransferTask) OnFailed() {
	task_group.TransferCoordinator.Done(context.WithoutCancel(t.Ctx()), t.groupID, false)
}

func (t *FileTransferTask) SetRetry(retry int, maxRetry int) {
	t.TaskData.SetRetry(retry, maxRetry)
	if retry == 0 &&
		(len(t.groupID) == 0 || // 重启恢复
			(t.GetErr() == nil && t.GetState() != tache.StatePending)) { // 手动重试
		t.groupID = stdpath.Join(t.DstStorageMp, t.DstActualPath)
		var payload any
		if t.TaskType == move {
			payload = task_group.SrcPathToRemove(stdpath.Join(t.SrcStorageMp, t.SrcActualPath))
		}
		task_group.TransferCoordinator.AddTask(t.groupID, payload)
	}
}

func supportsNamedNativeCopy(storage driver.Driver) bool {
	_, hasMkdir := storage.(driver.Mkdir)
	if !hasMkdir {
		_, hasMkdir = storage.(driver.MkdirResult)
	}
	_, hasCopy := storage.(driver.Copy)
	if !hasCopy {
		_, hasCopy = storage.(driver.CopyResult)
	}
	_, hasMove := storage.(driver.Move)
	if !hasMove {
		_, hasMove = storage.(driver.MoveResult)
	}
	_, hasRename := storage.(driver.Rename)
	if !hasRename {
		_, hasRename = storage.(driver.RenameResult)
	}
	_, hasRemove := storage.(driver.Remove)
	return hasMkdir && hasCopy && hasMove && hasRename && hasRemove
}

// localPathOf returns the real filesystem path of obj when the driver supports
// direct local reads. It is used to avoid copying local videos to a temp file
// just so the thumbnail worker can read them again.
func localPathOf(storage driver.Driver, obj model.Obj) (string, bool) {
	provider, ok := storage.(driver.LocalPathProvider)
	if !ok {
		return "", false
	}
	return provider.GetLocalPath(obj)
}

func supportsLocalPath(storage driver.Driver) bool {
	_, ok := storage.(driver.LocalPathProvider)
	return ok
}

func namedCopyStageObjectPath(stageDirPath, srcPath, dstName string) string {
	name := stdpath.Base(srcPath)
	if dstName != "" {
		name = dstName
	}
	return stdpath.Join(stageDirPath, name)
}

func copyNamedInStorage(ctx context.Context, storage driver.Driver, srcPath, dstDirPath, dstName string) error {
	stageDirPath := stdpath.Join(dstDirPath, ".openlist-copy-"+uuid.NewString())
	stageCtx := context.WithValue(ctx, conf.SkipHookKey, struct{}{})
	if err := op.MakeDir(stageCtx, storage, stageDirPath); err != nil {
		return errors.WithMessage(err, "failed create copy staging directory")
	}
	stageCreated := true
	removeStage := func() error {
		return op.Remove(stageCtx, storage, stageDirPath)
	}
	defer func() {
		if !stageCreated {
			return
		}
		if err := removeStage(); err != nil {
			log.WithError(err).Warnf("copy staging directory remains and requires cleanup: %s", stageDirPath)
		}
	}()

	if err := op.Copy(stageCtx, storage, srcPath, stageDirPath); err != nil {
		return errors.WithMessage(err, "failed copy object into staging directory")
	}
	srcName := stdpath.Base(srcPath)
	stageObjPath := namedCopyStageObjectPath(stageDirPath, srcPath, "")
	// Staging operations suppress hooks so intermediate paths stay invisible.
	// The final move intentionally uses the caller context to publish the target
	// and trigger the normal cache/update hooks exactly once.
	//
	// The object is moved out under its source name and renamed at the
	// destination afterwards: renaming it inside the staging directory first
	// would hand the backend a name it may rewrite (115 replaces a file name
	// that has no extension with the file's real extension), leaving the
	// follow-up move to look for a name that no longer exists.
	if err := op.Move(ctx, storage, stageObjPath, dstDirPath); err != nil {
		return errors.WithMessage(err, "failed move copied object from staging directory")
	}
	if srcName != dstName {
		published := stdpath.Join(dstDirPath, srcName)
		if err := op.Rename(ctx, storage, published, dstName); err != nil {
			// Do not leave a copy under the source name when the caller asked
			// for another name.
			if removeErr := op.Remove(stageCtx, storage, published); removeErr != nil {
				log.WithError(removeErr).Warnf("failed to remove copy published under %s", published)
			}
			return errors.WithMessage(err, "failed rename copied object in destination directory")
		}
	}
	if err := removeStage(); err != nil {
		return errors.WithMessagef(err, "failed remove copy staging directory %s; cleanup will be retried", stageDirPath)
	}
	stageCreated = false
	return nil
}

func transfer(ctx context.Context, taskType taskType, srcObjPath, dstDirPath, dstName string, skipHook ...bool) (task.TaskExtensionInfo, error) {
	srcStorage, srcObjActualPath, err := op.GetStorageAndActualPath(srcObjPath)
	if err != nil {
		return nil, errors.WithMessage(err, "failed get src storage")
	}
	dstStorage, dstDirActualPath, err := op.GetStorageAndActualPath(dstDirPath)
	if err != nil {
		return nil, errors.WithMessage(err, "failed get dst storage")
	}

	if srcStorage.GetStorage() == dstStorage.GetStorage() {
		if utils.IsBool(skipHook...) {
			ctx = context.WithValue(ctx, conf.SkipHookKey, struct{}{})
		}
		if taskType == copy || taskType == merge {
			if dstName != "" {
				if supportsNamedNativeCopy(srcStorage) {
					err = copyNamedInStorage(ctx, srcStorage, srcObjActualPath, dstDirActualPath, dstName)
					if !errors.Is(err, errs.NotImplement) && !errors.Is(err, errs.NotSupport) {
						return nil, err
					}
				}
			} else {
				err = op.Copy(ctx, srcStorage, srcObjActualPath, dstDirActualPath)
				if !errors.Is(err, errs.NotImplement) && !errors.Is(err, errs.NotSupport) {
					return nil, err
				}
			}
		} else {
			err = op.Move(ctx, srcStorage, srcObjActualPath, dstDirActualPath)
			if !errors.Is(err, errs.NotImplement) && !errors.Is(err, errs.NotSupport) {
				return nil, err
			}
		}
	}

	// Use the transfer path when native copy cannot preserve the destination
	// name or the source and destination storages differ.
	t := &FileTransferTask{
		TaskData: TaskData{
			SrcStorage:    srcStorage,
			DstStorage:    dstStorage,
			SrcActualPath: srcObjActualPath,
			DstActualPath: dstDirActualPath,
			DstName:       dstName,
			SrcStorageMp:  srcStorage.GetStorage().MountPath,
			DstStorageMp:  dstStorage.GetStorage().MountPath,
		},
		TaskType: taskType,
	}

	t.groupID = stdpath.Join(t.DstStorageMp, t.DstActualPath)
	task_group.TransferCoordinator.AddTask(t.groupID, nil)
	if ctx.Value(conf.NoTaskKey) != nil {
		var callback func(nextTask *FileTransferTask) error
		hasSuccess := false
		callback = func(nextTask *FileTransferTask) error {
			nextTask.Base.SetCtx(ctx)
			err := nextTask.RunWithNextTaskCallback(callback)
			if err == nil {
				hasSuccess = true
			}
			return err
		}
		if d := sharedCopyDedup(ctx); d != nil {
			t.dedup = d
		} else {
			t.dedup = inlineCopyDedup(ctx, taskType, dstDirPath)
		}
		t.Base.SetCtx(ctx)
		err = t.RunWithNextTaskCallback(callback)
		if err == nil {
			hasSuccess = true
		}
		if taskType == move {
			task_group.TransferCoordinator.AppendPayload(t.groupID, task_group.SrcPathToRemove(srcObjPath))
		}
		task_group.TransferCoordinator.Done(context.WithoutCancel(ctx), t.groupID, hasSuccess)
		return nil, err
	}

	// 启用排重时，顶层任务负责持有本次请求的索引；索引仍在后台构建，
	// 任务先登记，让界面能看到「收集目标视频」进度，不必等扫描完才出现任务。
	if (taskType == copy || taskType == merge) && copyDedupRequested(ctx) {
		if t.dedup = sharedCopyDedup(ctx); t.dedup == nil {
			t.dedup = NewCopyDedup(ctx, dstDirPath)
		}
	}

	t.Creator, _ = ctx.Value(conf.UserKey).(*model.User)
	t.ApiUrl = conf.GetApiUrl(ctx)
	// 自动重试次数在任务创建时确定：设置项改了只影响之后新建的任务。
	if taskType == move {
		t.SetRetry(0, setting.GetInt(conf.TaskMoveMaxRetry, conf.Conf.Tasks.Move.MaxRetry))
	} else {
		t.SetRetry(0, setting.GetInt(conf.TaskCopyMaxRetry, conf.Conf.Tasks.Copy.MaxRetry))
	}
	if taskType == copy || taskType == merge {
		CopyTaskManager.Add(t)
	} else {
		task_group.TransferCoordinator.AppendPayload(t.groupID, task_group.SrcPathToRemove(srcObjPath))
		MoveTaskManager.Add(t)
	}
	return t, nil
}

// newDedup 仅在本次请求启用了排重（上下文带标记）时创建索引；
// 未启用时返回 nil，复制逻辑与原来完全一致。
func (t *FileTransferTask) newDedup() *CopyDedup {
	if !copyDedupRequested(t.Ctx()) {
		return nil
	}
	if d := sharedCopyDedup(t.Ctx()); d != nil {
		return d
	}
	return NewCopyDedup(t.Ctx(), stdpath.Join(t.DstStorageMp, t.DstActualPath))
}

func (t *FileTransferTask) RunWithNextTaskCallback(f func(nextTask *FileTransferTask) error) error {
	t.Status = "getting src object"
	srcObj, err := op.Get(t.Ctx(), t.SrcStorage, t.SrcActualPath)
	if err != nil {
		return errors.WithMessagef(err, "failed get src [%s] file", t.SrcActualPath)
	}

	if srcObj.IsDir() {
		t.Status = "src object is dir, listing objs"
		objs, err := op.List(t.Ctx(), t.SrcStorage, t.SrcActualPath, model.ListArgs{})
		if err != nil {
			return errors.WithMessagef(err, "failed list src [%s] objs", t.SrcActualPath)
		}
		dstName := srcObj.GetName()
		if t.DstName != "" {
			dstName = t.DstName
		}
		dstActualPath := stdpath.Join(t.DstActualPath, dstName)
		if err := op.MakeDir(t.Ctx(), t.DstStorage, dstActualPath); err != nil {
			return errors.WithMessagef(err, "failed create dst dir [%s]", dstActualPath)
		}
		// 复制排重：本次请求的顶层任务负责收集「目标文件夹（递归）」里的视频，
		// 构建一次索引后传给所有子任务。目标就是用户选中的 D 文件夹，
		// 而不是 D 下面按源文件夹新建的那个子目录。
		// 子任务没有自己的索引，要等顶层任务构建好后随任务一起传下去。
		if (t.TaskType == copy || t.TaskType == merge) && t.dedup == nil {
			t.dedup = t.newDedup()
		}
		if t.dedup != nil {
			t.Status = "collecting destination videos for dedup"
			_ = t.dedup.waitReady()
			if t.Ctx().Err() != nil {
				return t.Ctx().Err()
			}
		}
		existedObjs := make(map[string]bool)
		if t.TaskType == merge {
			dstObjs, err := op.List(t.Ctx(), t.DstStorage, dstActualPath, model.ListArgs{})
			if err != nil && !errors.Is(err, errs.ObjectNotFound) {
				// 目标文件夹不存在的情况不是错误，会在之后新建文件夹
				// 这种情况显然不需要统计existedObjs，dstObjs保持为nil，下面这个for将不会执行
				return errors.WithMessagef(err, "failed list dst [%s] objs", dstActualPath)
			}
			for _, obj := range dstObjs {
				if err := t.Ctx().Err(); err != nil {
					return err
				}
				if !obj.IsDir() {
					existedObjs[obj.GetName()] = true
				}
			}
		}

		// 排重索引还没构建完时，子任务会继承「收集目标视频」的状态，
		// 让用户在任务列表里看到进度而不是空状态。
		childStatus := ""
		if t.dedup != nil && t.dedup.Pending() {
			childStatus = t.Status
		}
		for _, obj := range objs {
			if err := t.Ctx().Err(); err != nil {
				return err
			}

			if t.TaskType == merge && !obj.IsDir() && existedObjs[obj.GetName()] {
				// skip existed file
				continue
			}

			err = f(&FileTransferTask{
				TaskType: t.TaskType,
				TaskData: TaskData{
					TaskExtension: task.TaskExtension{
						Creator: t.Creator,
						ApiUrl:  t.ApiUrl,
					},
					SrcStorage:    t.SrcStorage,
					DstStorage:    t.DstStorage,
					SrcActualPath: stdpath.Join(t.SrcActualPath, obj.GetName()),
					DstActualPath: dstActualPath,
					SrcStorageMp:  t.SrcStorageMp,
					DstStorageMp:  t.DstStorageMp,
					Status:        childStatus,
				},
				groupID: t.groupID,
				dedup:   t.dedup,
			})
			if err != nil {
				return err
			}
		}
		t.Status = fmt.Sprintf("src object is dir, added all %s tasks of objs", t.TaskType)
		return nil
	}

	// 复制排重：目标里已有「大小 + 时长」都一致的视频时跳过复制。
	// 读取时长要访问网络，放到后台别处执行，这里只做本地索引比对。
	if (t.TaskType == copy || t.TaskType == merge) && t.dedup != nil {
		if t.dedup.shouldSkip(stdpath.Join(t.SrcStorageMp, t.SrcActualPath), srcObj.GetName(), srcObj.GetSize()) {
			t.Status = dedupSkipStatus()
			// 任务照常算成功，但要标记为跳过：界面上「跳过」不能显示成「完成」。
			t.SetSkipped(true)
			t.SetProgress(100)
			return nil
		}
	}

	t.Status = "getting src object link"
	link, srcObj, err := op.Link(t.Ctx(), t.SrcStorage, t.SrcActualPath, model.LinkArgs{})
	if err != nil {
		return errors.WithMessagef(err, "failed get [%s] link", t.SrcActualPath)
	}
	// any link provided is seekable
	streamObj := srcObj
	dstName := srcObj.GetName()
	if t.DstName != "" {
		dstName = t.DstName
		streamObj = &model.ObjWrapName{Name: t.DstName, Obj: srcObj}
	}
	ss, err := stream.NewSeekableStream(&stream.FileStream{
		Obj: streamObj,
		Ctx: t.Ctx(),
	}, link)
	if err != nil {
		_ = link.Close()
		return errors.WithMessagef(err, "failed get [%s] stream", t.SrcActualPath)
	}
	t.SetTotalBytes(ss.GetSize())

	// 视频复制时顺带生成缩略图和雪碧图。
	// 若源是本机存储，可以直接用源文件抽帧；若目标是本机存储，可以在上传完成后
	// 直接读目标文件。两种情况都不需要先复制一份本地临时副本，也避免待补任务
	// 再从目标存储回读视频。只有源和目标都不在本机时才走原来的临时副本逻辑。
	shouldCapture := videothumb.ShouldCapture(dstName, ss.GetSize())
	srcLocalPath, srcLocal := "", false
	if shouldCapture {
		srcLocalPath, srcLocal = localPathOf(t.SrcStorage, srcObj)
	}
	// 移动任务完成后源文件会被删除，不能把缩略图任务继续指向源路径；
	// 复制/合并任务源文件会保留，可以直接读取。
	srcLocalUsable := srcLocal && t.TaskType != move
	dstLocalCapable := shouldCapture && supportsLocalPath(t.DstStorage)
	useCapture := shouldCapture && !srcLocalUsable && !dstLocalCapable
	if useCapture {
		handled, err := t.copyWithThumbnail(ss, srcObj, dstName)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
		// 队列已满：不等待，直接走下面的普通复制。
		// 缩略图生成比复制慢得多，在这里排队会把复制 worker 一起堵住，
		// 导致后续所有文件都停在「排队中」。记入待补清单，复制完成后由后台
		// 自动从目标文件补生成缩略图（不需要再手动刮削）。
		log.Infof("[videothumb] %s：缩略图队列已满，先复制，稍后自动补生成缩略图", dstName)
		t.thumbPending = true
	}

	videothumb.Wait115(t.Ctx(), t.DstStorage, dstName)
	t.Status = "uploading"
	// 驱动是否回调进度因存储而异（有的完全不回调），速度统一按「源被读出的字节」计。
	counted := task.NewCountingFileStreamer(ss, ss.GetSize(), func(done, _ int64) {
		t.SetDoneBytes(done)
	})
	err = op.Put(context.WithValue(t.Ctx(), conf.SkipHookKey, struct{}{}), t.DstStorage, t.DstActualPath, counted, t.SetProgress)
	if err == nil && shouldCapture {
		// 复制成功后再安排缩略图任务：本机路径优先直读，只有都拿不到本地路径时
		// 才退回到从目标虚拟路径补生成。
		dstVideoPath := stdpath.Join(t.DstStorageMp, t.DstActualPath, dstName)
		dstDir := stdpath.Join(t.DstStorageMp, t.DstActualPath)
		switch {
		case srcLocalUsable:
			if !t.enqueueLocalThumbnail(srcLocalPath, dstName) {
				videothumb.Pending().AddWithLocal(dstVideoPath, dstDir, srcLocalPath, true)
				videothumb.WakePending()
			}
		case dstLocalCapable:
			if dstLocalPath, ok := t.uploadedLocalPath(dstName); ok {
				if !t.enqueueLocalThumbnail(dstLocalPath, dstName) {
					videothumb.Pending().AddWithLocal(dstVideoPath, dstDir, dstLocalPath, true)
					videothumb.WakePending()
				}
			} else {
				// 本地路径解析失败时保留原来的兜底行为。
				videothumb.Pending().Add(dstVideoPath, dstDir)
				videothumb.WakePending()
			}
		case t.thumbPending:
			// 远程源 + 远程目标且缩略图队列已满：只能稍后从目标回读。
			videothumb.Pending().Add(dstVideoPath, dstDir)
			videothumb.WakePending()
		}
	}
	return err
}

// copyWithThumbnail 复制视频并保留本地副本，上传成功后把缩略图/雪碧图生成交给后台队列。
//
// 返回 handled=false 表示缩略图队列已满，没有执行任何操作，调用方应走普通复制。
// 这里只做非阻塞的队列预留：缩略图生成很慢，不能让它拖住复制 worker。
func (t *FileTransferTask) copyWithThumbnail(ss *stream.SeekableStream, srcObj model.Obj, dstName string) (handled bool, err error) {
	if !videothumb.Acquire() {
		return false, nil
	}
	release := true
	defer func() {
		if release {
			videothumb.Release()
		}
	}()

	capture, capErr := videothumb.NewCapture(dstName)
	if capErr != nil {
		log.Warnf("[videothumb] %s：创建临时文件失败，改为普通复制（%v）", dstName, capErr)
		return false, nil
	}
	t.Status = "copying to local temp for thumbnail"
	err = copyStreamToCapture(t.Ctx(), t, ss, capture)
	if closeErr := capture.CloseWriter(); err == nil {
		err = closeErr
	}
	_ = ss.Close()
	if err != nil {
		capture.Remove()
		return true, errors.WithMessagef(err, "failed cache [%s] locally for thumbnail", t.SrcActualPath)
	}
	f, openErr := capture.Open()
	if openErr != nil {
		capture.Remove()
		return true, errors.WithMessagef(openErr, "failed reopen cached [%s]", t.SrcActualPath)
	}
	file := &stream.FileStream{
		Obj: &model.Object{
			Name:     dstName,
			Size:     capture.Size(),
			Modified: srcObj.ModTime(),
		},
		Reader:   f,
		Mimetype: utils.GetMimeType(dstName),
	}
	file.Add(f)
	videothumb.Wait115(t.Ctx(), t.DstStorage, dstName)
	t.Status = "uploading"
	// 上传阶段同样按源被读出的字节计速度；进度仍以驱动的回调为准并映射到后 50%。
	counted := task.NewCountingFileStreamer(file, file.GetSize(), func(done, _ int64) {
		t.SetDoneBytes(done)
	})
	putErr := op.Put(context.WithValue(t.Ctx(), conf.SkipHookKey, struct{}{}), t.DstStorage, t.DstActualPath, counted, func(p float64) {
		t.SetProgress(50 + p/2)
	})
	if putErr != nil {
		capture.Remove()
		return true, putErr
	}
	// 前面预留的位置随任务一起交给后台队列，由 worker 处理完时归还。
	release = false
	videothumb.Enqueue(&videothumb.Job{
		LocalPath:    capture.Path(),
		VideoName:    dstName,
		DstDir:       stdpath.Join(t.DstStorageMp, t.DstActualPath),
		DstVideoPath: stdpath.Join(t.DstStorageMp, t.DstActualPath, dstName),
	})
	return true, nil
}

// enqueueLocalThumbnail 在缩略图队列有空位时直接使用本机文件作为抽帧输入。
// KeepLocal=true 保证 worker 不会删除源/目标存储中的真实文件。
func (t *FileTransferTask) enqueueLocalThumbnail(localPath, dstName string) bool {
	if localPath == "" || !videothumb.Acquire() {
		return false
	}
	videothumb.Enqueue(&videothumb.Job{
		LocalPath:    localPath,
		KeepLocal:    true,
		VideoName:    dstName,
		DstDir:       stdpath.Join(t.DstStorageMp, t.DstActualPath),
		DstVideoPath: stdpath.Join(t.DstStorageMp, t.DstActualPath, dstName),
	})
	return true
}

// uploadedLocalPath 在目标存储支持本机直读时，上传完成后重新解析目标对象的
// 本地文件路径。缓存里通常已经有 op.Put 刚写入的对象。
func (t *FileTransferTask) uploadedLocalPath(dstName string) (string, bool) {
	obj, err := op.GetUnwrap(t.Ctx(), t.DstStorage, stdpath.Join(t.DstActualPath, dstName))
	if err != nil {
		return "", false
	}
	return localPathOf(t.DstStorage, obj)
}

// copyStreamToCapture 把源流写入本地临时文件，并把进度映射到整个复制任务的前 50%。
func copyStreamToCapture(ctx context.Context, t *FileTransferTask, reader io.Reader, capture *videothumb.Capture) error {
	total := t.GetTotalBytes()
	buf := make([]byte, 256*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := reader.Read(buf)
		if n > 0 {
			if _, werr := capture.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
			t.SetDoneBytes(written)
			if total > 0 {
				t.SetProgress(float64(written) / float64(total) * 50)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if total > 0 && written != total {
		log.Warnf("[videothumb] 本地临时副本大小与源不一致（期望 %d，实际 %d），仍继续上传", total, written)
	}
	return nil
}

var (
	CopyTaskManager *tache.Manager[*FileTransferTask]
	MoveTaskManager *tache.Manager[*FileTransferTask]
)
