package videothumb

import (
	"context"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
)

// Job 是一个待生成图片的本地视频副本。
type Job struct {
	// LocalPath 是可供 ffmpeg 直接读取的本地完整视频文件。
	LocalPath string
	// KeepLocal 为 true 时表示 LocalPath 属于存储中的真实文件（本机存储的
	// 源文件或目标文件），worker 处理完后不能删除；普通临时副本保持 false。
	KeepLocal bool
	VideoName string // 目标文件名
	DstDir    string // 目标目录的 OpenList 虚拟路径
	// DstVideoPath 是目标处视频的完整虚拟路径，用于生成失败后登记补生成。
	DstVideoPath string
}

// ArtifactNames 返回一个视频对应的缩略图/雪碧图文件名。duration<=0 时不加时长前缀。
func ArtifactNames(videoName string, duration float64) (thumbName, spriteName string, cols, rows, frames int) {
	cols, rows, frames = FramePlan(duration)
	base := CacheBaseName(videoName, duration)
	return base + ".jpg", SpriteName(videoName, duration, rows), cols, rows, frames
}

// UploadArtifact 上传一张图片到缓存镜像目录（供文件夹刮削复用）。
func UploadArtifact(ctx context.Context, cfg Config, dstDir, name string, data []byte) error {
	return uploadArtifact(ctx, cfg, dstDir, name, data, false)
}

// Process 按脚本规则生成缩略图和雪碧图（输入是复制时保留的本地副本）。
func Process(ctx context.Context, job *Job) error {
	cfg := LoadConfig()
	if !cfg.Enabled || !IsVideo(job.VideoName) {
		return nil
	}
	started := time.Now()

	duration := DurationFromName(job.VideoName)
	if duration <= 0 {
		d, err := ProbeDuration(ctx, cfg, job.LocalPath)
		if err != nil {
			return videoError("timeout", fmt.Sprintf("读取时长失败：%v", err), err)
		}
		duration = d
	}
	if duration <= 0 {
		return videoError("noframe", "无法获取视频时长（ffprobe 失败且文件名没有时长前缀）", nil)
	}
	frames, err := ExtractFrames(ctx, cfg, job.LocalPath, SpritePositions(duration, FramePlanCount(duration)), cfg.Width, cfg.DecodeWorkers)
	if err != nil {
		return err
	}
	return writeArtifacts(ctx, cfg, artifactRequest{
		VideoName: job.VideoName,
		DstDir:    job.DstDir,
		Duration:  duration,
		Frames:    frames,
		Started:   started,
	})
}

// FramePlanCount 返回给定时长需要抽取的帧数。
func FramePlanCount(duration float64) int {
	_, _, count := FramePlan(duration)
	return count
}

// ProcessVirtual 从目标处的 OpenList 虚拟路径读取视频并生成缩略图/雪碧图。
//
// 用于复制时因为队列已满而跳过缩略图的情形：视频已经复制完成，
// 稍后由补生成任务经本地流式代理读取目标文件补齐。
func ProcessVirtual(ctx context.Context, cfg Config, videoPath, videoName, dstDir string, size int64) error {
	if !cfg.Enabled || !IsVideo(videoName) {
		return nil
	}
	started := time.Now()
	duration := DurationFromName(videoName)
	if duration <= 0 {
		d, ok := probeVirtualDurationFast(ctx, cfg, videoPath, videoName, size)
		if !ok {
			d2, err := ProbeVirtualDuration(ctx, cfg, videoPath, size)
			if err == nil {
				d = d2
			}
		}
		if d <= 0 {
			return videoError("noframe", "无法获取视频时长", nil)
		}
		duration = d
	}
	proxyURL, release, err := OpenProxyURL(ctx, videoPath, size)
	if err != nil {
		return err
	}
	defer release()
	frames, err := ExtractSourceFrames(ctx, cfg, FrameSource{Input: proxyURL},
		SpritePositions(duration, FramePlanCount(duration)), cfg.Width, cfg.DecodeWorkers, nil)
	if err != nil {
		return err
	}
	return writeArtifacts(ctx, cfg, artifactRequest{
		VideoName: videoName,
		DstDir:    dstDir,
		Duration:  duration,
		Frames:    frames,
		Started:   started,
	})
}

type artifactRequest struct {
	VideoName string
	DstDir    string
	Duration  float64
	Frames    [][]byte
	Started   time.Time
}

// writeArtifacts 根据已抽好的帧生成并上传缩略图与雪碧图，已存在的文件不重复上传。
func writeArtifacts(ctx context.Context, cfg Config, req artifactRequest) error {
	cols, rows, count := FramePlan(req.Duration)
	_ = count
	base := CacheBaseName(req.VideoName, req.Duration)
	thumbName := base + ".jpg"
	spriteName := SpriteName(req.VideoName, req.Duration, rows)

	storage, dir, err := resolveMirror(cfg, req.DstDir)
	if err != nil {
		return err
	}
	entries, err := listCacheEntries(ctx, storage, dir)
	if err != nil {
		return err
	}
	needThumb := !existsNonzero(entries, thumbName)
	needSprite := !existsNonzero(entries, spriteName)
	if !needThumb && !needSprite {
		log.Infof("[videothumb] %s：缩略图/雪碧图已存在，跳过", req.VideoName)
		return nil
	}
	if len(req.Frames) < count {
		return videoError("noframe", fmt.Sprintf("帧数不足：需要 %d，实际 %d", count, len(req.Frames)), nil)
	}

	if needThumb {
		thumb := optimizeJPEG(ctx, req.Frames[count-1])
		if err := uploadArtifact(ctx, cfg, req.DstDir, thumbName, thumb, false); err != nil {
			return err
		}
		log.Infof("[videothumb] %s：缩略图完成（%d KB）", req.VideoName, len(thumb)/1024)
	}
	if needSprite {
		sprite, err := ComposeSpriteFromFrames(ctx, cfg, req.Frames[:count], cols, rows)
		if err != nil {
			return err
		}
		sprite = optimizeJPEG(ctx, sprite)
		if err := uploadArtifact(ctx, cfg, req.DstDir, spriteName, sprite, true); err != nil {
			return err
		}
		log.Infof("[videothumb] %s：雪碧图完成（%d KB）", req.VideoName, len(sprite)/1024)
		deleteOldSprites(ctx, storage, dir, base, spriteName)
	}
	log.Infof("[videothumb] %s：完成，用时 %.1fs", req.VideoName, time.Since(startedOr(req.Started)).Seconds())
	return nil
}

func startedOr(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now()
	}
	return t
}
