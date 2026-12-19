package videothumb

import (
	"context"
	"os"
	"path"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/op"
	log "github.com/sirupsen/logrus"
)

var (
	pendingWorkerOnce sync.Once
	pendingWake       chan struct{}
)

// startPendingWorker 启动复制后缩略图的自动补生成循环。
//
// 复制视频时，缩略图队列满或本地副本生成失败，视频会照常复制完成并记入
// Pending 清单；这里按退避间隔从目标虚拟路径重新生成，成功后移出清单。
func startPendingWorker() {
	pendingWorkerOnce.Do(func() {
		pendingWake = make(chan struct{}, 1)
		go pendingLoop()
	})
}

// WakePending 唤醒补生成循环（有新记录时调用）。
func WakePending() {
	if !queueStarted.Load() {
		return // 测试环境或尚未初始化
	}
	select {
	case pendingWake <- struct{}{}:
	default:
	}
}

func pendingLoop() {
	// 定时兜底：失败项按退避时间重试；唤醒用于新记录尽快开始。
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	// 每个路径下次可尝试的时间。
	nextTry := map[string]time.Time{}
	warnedDisabled := false
	for {
		select {
		case <-ticker.C:
		case <-pendingWake:
		}
		if Pending().Count() == 0 {
			continue
		}
		cfg := LoadConfig()
		if !cfg.Enabled {
			if !warnedDisabled {
				log.Infof("[videothumb] 缩略图功能已关闭，%d 个待补生成视频暂停处理", Pending().Count())
				warnedDisabled = true
			}
			continue
		}
		warnedDisabled = false
		runPendingOnce(cfg, nextTry)
	}
}

func runPendingOnce(cfg Config, nextTry map[string]time.Time) {
	store := Pending()
	list := store.List()
	if len(list) == 0 {
		return
	}
	maxAttempts := cfg.PendingRetries
	now := time.Now()
	for _, rec := range list {
		if rec.ExceededAttempts(maxAttempts) {
			log.Warnf("[videothumb] %s：补生成已失败 %d 次，放弃（%s）", rec.Path, rec.Attempts, rec.LastError)
			store.Remove(rec.Path)
			delete(nextTry, rec.Path)
			continue
		}
		if t, ok := nextTry[rec.Path]; ok && now.Before(t) {
			continue
		}
		videoName := path.Base(rec.Path)
		if !IsVideo(videoName) {
			store.Remove(rec.Path)
			delete(nextTry, rec.Path)
			continue
		}
		var size int64 = -1
		if storage, actual, serr := op.GetStorageAndActualPath(rec.Path); serr == nil {
			if o, gerr := op.GetUnwrap(context.Background(), storage, actual); gerr == nil && o != nil && !o.IsDir() {
				size = o.GetSize()
				if size < 0 {
					size = 0
				}
			}
		}
		if size < 0 {
			store.Fail(rec.Path, "目标文件不存在")
			nextTry[rec.Path] = time.Now().Add(pendingBackoff(rec.Attempts + 1))
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		var err error
		if rec.LocalPath != "" {
			if st, statErr := os.Stat(rec.LocalPath); statErr == nil && !st.IsDir() {
				err = Process(ctx, &Job{
					LocalPath:    rec.LocalPath,
					KeepLocal:    rec.KeepLocal,
					VideoName:    videoName,
					DstDir:       rec.Dir,
					DstVideoPath: rec.Path,
				})
			} else {
				// 源文件或目标本地文件已被删除/移动，回退到从目标虚拟路径读取。
				err = ProcessVirtual(ctx, cfg, rec.Path, videoName, rec.Dir, size)
			}
		} else {
			err = ProcessVirtual(ctx, cfg, rec.Path, videoName, rec.Dir, size)
		}
		cancel()
		if err == nil {
			store.Remove(rec.Path)
			delete(nextTry, rec.Path)
			log.Infof("[videothumb] %s：从目标文件补生成成功", rec.Path)
			continue
		}
		if ctx.Err() != nil && IsCanceled(err) {
			return
		}
		log.Warnf("[videothumb] %s：补生成失败（第 %d 次，%v）", rec.Path, rec.Attempts+1, err)
		store.Fail(rec.Path, err.Error())
		nextTry[rec.Path] = time.Now().Add(pendingBackoff(rec.Attempts + 1))
	}
}

// pendingBackoff 返回第 n 次失败后的等待时间：1 分钟、5 分钟、15 分钟……
func pendingBackoff(attempts int) time.Duration {
	switch {
	case attempts <= 1:
		return time.Minute
	case attempts == 2:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}
