package videothumb

import (
	"context"
	"path"
	"strings"
)

// ProbeLocalDuration 用最快的本地方式读取视频时长：MP4 索引只读 moov，
// AVI 只读文件头，其余交给调用方决定是否回退 ffprobe。
// 返回 ok=false 时表示这份文件无法用本地快速路径拿到时长。
func ProbeLocalDuration(ctx context.Context, cfg Config, local *LocalRange, name string) (float64, bool) {
	if local == nil || local.Size() <= 0 {
		return 0, false
	}
	ext := strings.ToLower(path.Ext(name))
	if ext == ".mp4" || ext == ".m4v" || ext == ".mov" || ext == ".qt" ||
		ext == ".mkv" || ext == ".webm" || ext == ".mk3d" || ext == ".m4s" || ext == ".f4v" {
		if index, err := prepareMP4Index(ctx, local, local.Size()); err == nil && index.duration > 0 {
			return index.duration, true
		}
	}
	// AVI 的时长写在文件头的 avih/dmlh 里，读 256KB 就能拿到，不必让 ffprobe
	// 去扫 30GB 的文件（大 AVI 上 ffprobe 会顺序读，必然超时）。
	if ext == ".avi" || ext == ".divx" || ext == ".xvid" {
		if d, err := probeAVIDuration(ctx, local, local.Size()); err == nil && d > 0 {
			return d, true
		}
	}
	return 0, false
}

// ProbeVirtualDuration 通过本地流式代理对 OpenList 虚拟路径做一次 ffprobe。
// 适用于 MP4/AVI 快速路径失败、或其它容器（TS、WMV 等）的情况。
func ProbeVirtualDuration(ctx context.Context, cfg Config, virtualPath string, size int64) (float64, error) {
	proxyURL, release, err := OpenProxyURL(ctx, virtualPath, size)
	if err != nil {
		return 0, err
	}
	defer release()
	d, err := ProbeSourceDuration(ctx, cfg, FrameSource{Input: proxyURL})
	if err != nil {
		return 0, err
	}
	return d, nil
}

// probeVirtualDurationFast 用本地 Range 读取（只读 moov/文件头）快速获取虚拟路径视频的时长。
func probeVirtualDurationFast(ctx context.Context, cfg Config, virtualPath, name string, size int64) (float64, bool) {
	local, err := NewLocalRange(ctx, virtualPath, size)
	if err != nil {
		return 0, false
	}
	defer local.Close()
	return ProbeLocalDuration(ctx, cfg, local, name)
}
