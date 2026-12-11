package fs

import (
	"context"
	stdpath "path"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/videothumb"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
)

// copyDedup 实现「复制排重」：复制前先递归收集目标文件夹内的全部视频，
// 建立「文件大小 → 视频列表」索引；源视频若在目标里能找到大小完全一致、
// 并且时长也一致的视频，就认为内容相同，直接跳过复制。
//
// 只按「大小 + 时长」比较，因此文件名不同、所处目录不同但内容相同的视频
// 也能被识别出来，适合把一个更新过的文件夹再次复制进已有的大库。
//
// 并发安全：索引构建在后台 goroutine 里写入，复制任务并发读取，全部经 lock 保护。
type copyDedup struct {
	ctx   context.Context
	root  string // 目标根目录（OpenList 虚拟路径）
	index map[int64][]dedupEntry
	lock  sync.Mutex
	ready chan struct{} // 索引构建完成后关闭
	err   error         // 索引构建错误：构建完成前只写，完成后只读

	durationMu    sync.Mutex
	durationCache map[string]float64

	skipped int64
	scanned int64
}

type dedupEntry struct {
	virtualPath string // OpenList 虚拟路径
	name        string
	size        int64
}

// CopyDedup 是一次复制请求内的排重索引。
//
// 构造时会在后台递归收集目标文件夹里的全部视频；同一个复制请求里的所有
// 文件共用一份索引，并发的文件任务只读取它。
type CopyDedup struct {
	d *copyDedup
}

// NewCopyDedup 解析目标文件夹并开始在后台收集其（含所有子目录）视频。
// 索引构建使用脱离请求取消的上下文，HTTP 请求返回后仍会继续。
func NewCopyDedup(ctx context.Context, dstDirVirtual string) *CopyDedup {
	ctx = context.WithoutCancel(ctx)
	storage, actual, err := op.GetStorageAndActualPath(dstDirVirtual)
	if err != nil {
		// 目标目录还不存在时没什么可排重的：返回空索引。
		d := &copyDedup{
			ctx:           ctx,
			root:          dstDirVirtual,
			index:         make(map[int64][]dedupEntry),
			ready:         make(chan struct{}),
			durationCache: make(map[string]float64),
		}
		close(d.ready)
		return &CopyDedup{d: d}
	}
	d := &copyDedup{
		ctx:           ctx,
		root:          stdpath.Join(storage.GetStorage().MountPath, actual),
		index:         make(map[int64][]dedupEntry),
		ready:         make(chan struct{}),
		durationCache: make(map[string]float64),
	}
	go d.buildIndex()
	return &CopyDedup{d: d}
}

// waitReady 等待索引构建结束。
func (c *CopyDedup) waitReady() error {
	if c == nil || c.d == nil {
		return nil
	}
	return c.d.waitReady()
}

// Pending 表示索引是否仍在构建。
func (c *CopyDedup) Pending() bool {
	if c == nil || c.d == nil {
		return false
	}
	select {
	case <-c.d.ready:
		return false
	default:
		return true
	}
}

// Skipped 返回目前已跳过复制的视频数。
func (c *CopyDedup) Skipped() int64 {
	if c == nil || c.d == nil {
		return 0
	}
	c.d.lock.Lock()
	defer c.d.lock.Unlock()
	return c.d.skipped
}

// waitReady 等待索引构建结束（或复制任务被取消）。
func (d *copyDedup) waitReady() error {
	select {
	case <-d.ready:
		return d.err
	case <-d.ctx.Done():
		return d.ctx.Err()
	}
}

// dedupScanTimeout 限制目标目录扫描时间，避免异常存储让复制任务无限等待。
const dedupScanTimeout = 30 * time.Minute

// buildIndex 递归收集目标根目录内的视频。
func (d *copyDedup) buildIndex() {
	defer close(d.ready)
	ctx, cancel := context.WithTimeout(d.ctx, dedupScanTimeout)
	defer cancel()
	if err := d.walk(ctx, d.root); err != nil {
		d.err = err
		log.Warnf("[copy-dedup] 收集目标目录 %s 的视频失败，排重只对已收集到的文件生效: %v", d.root, err)
	}
	log.Infof("[copy-dedup] 目标 %s 的视频索引构建完成：%d 个视频，%d 种大小", d.root, d.scanned, len(d.index))
}

// walk 递归遍历目录，只收集视频。
func (d *copyDedup) walk(ctx context.Context, root string) error {
	queue := []string{root}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur := queue[0]
		queue = queue[1:]
		storage, actual, err := op.GetStorageAndActualPath(cur)
		if err != nil {
			// 目标目录还不存在（复制到新文件夹）时没有可去重的内容。
			if errors.Is(errors.Cause(err), errs.ObjectNotFound) {
				continue
			}
			return err
		}
		// Refresh 强制回源列目录：目标是「已有的大库」，缓存可能已被外部客户端
		// 修改过；用旧缓存会漏判重复、把同一视频再复制一份。
		objs, err := op.List(ctx, storage, actual, model.ListArgs{Refresh: true})
		if err != nil {
			if errors.Is(errors.Cause(err), errs.ObjectNotFound) {
				continue
			}
			return err
		}
		for _, obj := range objs {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := obj.GetName()
			virtual := stdpath.Join(cur, name)
			if obj.IsDir() {
				queue = append(queue, virtual)
				continue
			}
			size := obj.GetSize()
			if !videothumb.IsVideo(name) || size <= 0 {
				continue
			}
			d.lock.Lock()
			d.index[size] = append(d.index[size], dedupEntry{virtualPath: virtual, name: name, size: size})
			d.scanned++
			d.lock.Unlock()
		}
	}
	return nil
}

// shouldSkip 判断是否跳过复制；是的话内部已记录日志与统计。
func (t *CopyDedup) shouldSkip(srcVirtual, name string, size int64) bool {
	if t == nil || t.d == nil {
		return false
	}
	return t.d.isDuplicate(srcVirtual, name, size)
}

// isDuplicate 判断源视频是否已经存在于目标索引中。返回 true 表示可以跳过复制。
//
// srcVirtual 是源文件的虚拟路径；同名同路径的文件（复制到自己所在目录）不算重复。
func (d *copyDedup) isDuplicate(srcVirtual, name string, size int64) bool {
	if !videothumb.IsVideo(name) || size <= 0 {
		return false
	}
	// 必须先等索引构建结束：否则目标里的同大小文件可能尚未入索引，
	// 被误判为「不重复」而多复制一份。索引只构建一次，之后的调用立即返回。
	if err := d.waitReady(); err != nil {
		return false
	}
	d.lock.Lock()
	candidates := append([]dedupEntry(nil), d.index[size]...)
	d.lock.Unlock()
	if len(candidates) == 0 {
		return false
	}

	srcDuration, ok := d.durationOf(srcVirtual, name, size)
	if !ok {
		log.Infof("[copy-dedup] %s：读取时长失败，跳过排重，照常复制", name)
		return false
	}
	for _, cand := range candidates {
		if cand.virtualPath == srcVirtual {
			continue
		}
		dstDuration, ok := d.durationOf(cand.virtualPath, cand.name, cand.size)
		if !ok {
			continue
		}
		if sameDuration(srcDuration, dstDuration) {
			log.Infof("[copy-dedup] 跳过 %s（与 %s 大小 %d 字节、时长 %.1fs 一致）",
				name, cand.virtualPath, size, srcDuration)
			d.lock.Lock()
			d.skipped++
			d.lock.Unlock()
			return true
		}
	}
	return false
}

// durationOf 读取视频时长，同一个文件只探测一次；失败结果也缓存。
func (d *copyDedup) durationOf(virtualPath, name string, size int64) (float64, bool) {
	// 文件名带 HH.MM.SS_ 前缀时直接取，不必读文件。
	if dur := videothumb.DurationFromName(name); dur > 0 {
		return dur, true
	}
	d.durationMu.Lock()
	cached, cachedOK := d.durationCache[virtualPath]
	d.durationMu.Unlock()
	if cachedOK {
		return cached, cached > 0
	}

	ctx := d.ctx
	cfg := videothumb.LoadConfig()

	// 优先用本地流式代理 + 容器头解析，避免 ffprobe 顺序下载大文件。
	if local, err := videothumb.NewLocalRange(ctx, virtualPath, size); err == nil {
		dur, ok := videothumb.ProbeLocalDuration(ctx, cfg, local, name)
		_ = local.Close()
		if ok {
			d.storeDuration(virtualPath, dur)
			return dur, true
		}
	}

	// 回退到 ffprobe（经由本地流式代理）。
	dur, err := videothumb.ProbeVirtualDuration(ctx, cfg, virtualPath, size)
	if err != nil || dur <= 0 {
		d.storeDuration(virtualPath, 0)
		return 0, false
	}
	d.storeDuration(virtualPath, dur)
	return dur, true
}

func (d *copyDedup) storeDuration(virtualPath string, dur float64) {
	d.durationMu.Lock()
	d.durationCache[virtualPath] = dur
	d.durationMu.Unlock()
}

// durationTolerance 是判定「时长一致」的最大误差（秒）。
//
// 真正的重复文件用同一种方式读出来时长完全相同；需要容忍的只有文件名
// 自带的 HH.MM.SS_ 前缀与 ffprobe 实际时长之间的舍入差，最多 0.5 秒。
const durationTolerance = 0.6

// sameDuration 判断两个时长是否视为一致。误差超过 durationTolerance 即认为
// 是内容不同的视频（例如同大小但时长差 1 秒以上的两个版本）。
func sameDuration(a, b float64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	return diff <= durationTolerance
}

// dedupSkipStatus 是任务被排重跳过时展示的状态。
func dedupSkipStatus() string {
	return "skipped: duplicate video in destination"
}

// copyDedupKey 是复制请求里「启用排重」的上下文标记。
type copyDedupKey struct{}

// WithCopyDedup 在复制请求的上下文里启用排重。
// 只有显式调用的入口（如带 dedup 参数的 /fs/copy）才会开启，
// 其余调用方的复制行为完全不变。
func WithCopyDedup(ctx context.Context) context.Context {
	return context.WithValue(ctx, copyDedupKey{}, true)
}

// copyDedupIndexKey 在复制请求的上下文里携带共享的排重索引，
// 一次请求选中多个文件/文件夹时只扫一遍目标目录。
type copyDedupIndexKey struct{}

// ShareCopyDedup 为整次复制请求创建一份排重索引并放进上下文。
// 未启用排重时原样返回上下文。
func ShareCopyDedup(ctx context.Context, dstDirVirtual string) context.Context {
	if !copyDedupRequested(ctx) {
		return ctx
	}
	return context.WithValue(ctx, copyDedupIndexKey{}, NewCopyDedup(ctx, dstDirVirtual))
}

// sharedCopyDedup 取出请求共享的排重索引；没有时返回 nil。
func sharedCopyDedup(ctx context.Context) *CopyDedup {
	d, _ := ctx.Value(copyDedupIndexKey{}).(*CopyDedup)
	return d
}

// copyDedupRequested 判断本次复制请求是否启用了排重。
func copyDedupRequested(ctx context.Context) bool {
	on, _ := ctx.Value(copyDedupKey{}).(bool)
	return on
}

// inlineCopyDedup 给同步执行（NoTaskKey）的复制提供排重索引，
// 在 transfer 入口调用，保证这类复制也能跳过重复视频。
func inlineCopyDedup(ctx context.Context, taskType taskType, dstDirVirtual string) *CopyDedup {
	if taskType != copy && taskType != merge {
		return nil
	}
	if !copyDedupRequested(ctx) {
		return nil
	}
	return NewCopyDedup(ctx, dstDirVirtual)
}
