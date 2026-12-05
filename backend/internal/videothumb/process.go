package videothumb

import (
	"context"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"
)

// Job 是一个待生成图片的本地视频副本。
type Job struct {
	LocalPath string // 本地完整视频文件（处理完删除）
	VideoName string // 目标文件名
	DstDir    string // 目标目录的 OpenList 虚拟路径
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

// Process 按脚本规则生成缩略图和雪碧图。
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

	cols, rows, count := FramePlan(duration)
	base := CacheBaseName(job.VideoName, duration)
	thumbName := base + ".jpg"
	spriteName := SpriteName(job.VideoName, duration, rows)

	storage, dir, err := resolveMirror(cfg, job.DstDir)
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
		log.Infof("[videothumb] %s：缩略图/雪碧图已存在，跳过", job.VideoName)
		return nil
	}

	positions := SpritePositions(duration, count)
	log.Infof("[videothumb] %s：时长 %.1fs · 雪碧图 %dx%d（%d 帧）", job.VideoName, duration, cols, rows, count)
	frames, err := ExtractFrames(ctx, cfg, job.LocalPath, positions, cfg.Width, cfg.DecodeWorkers)
	if err != nil {
		return err
	}

	if needThumb {
		thumb := frames[len(frames)-1]
		if err := uploadArtifact(ctx, cfg, job.DstDir, thumbName, thumb, false); err != nil {
			return err
		}
		log.Infof("[videothumb] %s：缩略图完成（%d KB）", job.VideoName, len(thumb)/1024)
	}
	if needSprite {
		sprite, err := ComposeSprite(ctx, cfg, frames, cols, rows)
		if err != nil {
			return err
		}
		if err := uploadArtifact(ctx, cfg, job.DstDir, spriteName, sprite, true); err != nil {
			return err
		}
		log.Infof("[videothumb] %s：雪碧图完成（%d KB）", job.VideoName, len(sprite)/1024)
		deleteOldSprites(ctx, storage, dir, base, spriteName)
	}
	log.Infof("[videothumb] %s：完成，用时 %.1fs", job.VideoName, time.Since(started).Seconds())
	return nil
}
