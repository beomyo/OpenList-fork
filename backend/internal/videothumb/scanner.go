package videothumb

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

// ScanRateLimiter 限制外部列目录请求的速率（次/秒），0 表示不限速。
// 源目录和缓存镜像目录共用同一个预算，和脚本的 --scan-rate 行为一致。
type ScanRateLimiter struct {
	interval time.Duration
	mu       chan struct{}
	next     time.Time
}

// NewScanRateLimiter rate<=0 时返回 nil（调用方直接判断 nil 即可）。
func NewScanRateLimiter(rate float64) *ScanRateLimiter {
	if rate <= 0 {
		return nil
	}
	l := &ScanRateLimiter{interval: time.Duration(float64(time.Second) / rate)}
	l.mu = make(chan struct{}, 1)
	l.mu <- struct{}{}
	return l
}

// Wait 阻塞到下一次允许请求的时刻；ctx 取消时返回错误。
func (l *ScanRateLimiter) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	select {
	case <-l.mu:
	case <-ctx.Done():
		return ctx.Err()
	}
	now := time.Now()
	start := now
	if l.next.After(now) {
		start = l.next
	}
	l.next = start.Add(l.interval)
	l.mu <- struct{}{} // 释放锁
	if wait := time.Until(start); wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// 列目录与上传直接走 op 包：本包不能引用 fs（fs 在复制流程里引用本包，
// 否则形成循环依赖）。下面几个包装负责把虚拟路径拆成“存储 + 实际路径”。

// ListDir 列出一个虚拟路径下的条目（带限速）。
func ListDir(ctx context.Context, limiter *ScanRateLimiter, virtualPath string) ([]model.Obj, error) {
	if err := limiter.Wait(ctx); err != nil {
		return nil, err
	}
	storage, actual, err := op.GetStorageAndActualPath(virtualPath)
	if err != nil {
		return nil, err
	}
	objs, err := op.List(ctx, storage, actual, model.ListArgs{ReqPath: virtualPath})
	if err != nil {
		if errs.IsObjectNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return objs, nil
}

// ListCacheDir 列出缓存镜像目录里的已有图片；目录不存在时返回空 map。
func ListCacheDir(ctx context.Context, limiter *ScanRateLimiter, cfg Config, dstDir string) (map[string]int64, error) {
	if err := limiter.Wait(ctx); err != nil {
		return nil, err
	}
	storage, dir, err := resolveMirror(cfg, dstDir)
	if err != nil {
		return nil, err
	}
	return listCacheEntries(ctx, storage, dir)
}

// utilsFixPath 规范化虚拟路径（去掉多余的 / 和 .）。
func utilsFixPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

// 目录是否可能包含可以跳过的内容：缓存根及其子目录、隐藏目录等。
func shouldSkipDir(name string) bool {
	if name == "" || name == "." || name == ".." {
		return true
	}
	// 回收站 / 隐藏目录不做处理。
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "#recycle", "$recycle.bin", "system volume information", "__macosx":
		return true
	}
	return false
}

// isUnderCacheRoot 判断 srcPath 是否落在缓存根内，避免递归刮削自己生成的图片。
func isUnderCacheRoot(cacheRoot, srcPath string) bool {
	root, err := MirrorDir(cacheRoot, "/")
	if err != nil {
		// cacheRoot 本身非法时退化为简单的字符串比较。
		root = path.Clean("/" + strings.TrimSpace(cacheRoot))
	}
	src := path.Clean(srcPath)
	return src == root || strings.HasPrefix(src+"/", root+"/")
}

// isVideoObj 判断一个目录项是否为视频文件（扩展名或 MIME）。
func isVideoObj(obj model.Obj) bool {
	if obj.IsDir() {
		return false
	}
	if IsVideo(obj.GetName()) {
		return true
	}
	// 目录列表返回的是 model.Object，MIME 只能从扩展名推断；
	// 保留这个判断以便以后换成带 MIME 的包装对象。
	if m, ok := obj.(interface{ GetMimetype() string }); ok {
		if strings.HasPrefix(strings.ToLower(m.GetMimetype()), "video/") {
			return true
		}
	}
	return false
}
