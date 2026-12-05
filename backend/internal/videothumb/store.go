package videothumb

import (
	"bytes"
	"context"
	stdpath "path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	log "github.com/sirupsen/logrus"
)

// resolveMirror 把目标目录映射到缓存镜像目录。
func resolveMirror(cfg Config, dstDir string) (driver.Driver, string, error) {
	virtualDir, err := MirrorDir(cfg.CacheRoot, dstDir)
	if err != nil {
		return nil, "", err
	}
	return op.GetStorageAndActualPath(virtualDir)
}

// listCacheEntries 列出缓存目录，值是该文件的大小；-1 表示服务器没有提供大小。
func listCacheEntries(ctx context.Context, storage driver.Driver, dir string) (map[string]int64, error) {
	entries := make(map[string]int64)
	objs, err := op.List(ctx, storage, dir, model.ListArgs{})
	if err != nil {
		if errs.IsObjectNotFound(err) {
			return entries, nil
		}
		return entries, err
	}
	for _, obj := range objs {
		if !obj.IsDir() {
			entries[obj.GetName()] = obj.GetSize()
		}
	}
	return entries, nil
}

// existsNonzero 与脚本一致：文件存在且大小未知或大于 0 才算已上传。
func existsNonzero(entries map[string]int64, name string) bool {
	size, ok := entries[name]
	return ok && size != 0
}

// uploadArtifact 上传图片；失败时按设置重试。
func uploadArtifact(ctx context.Context, cfg Config, dstDir, name string, data []byte, overwrite bool) error {
	storage, dir, err := resolveMirror(cfg, dstDir)
	if err != nil {
		return err
	}
	if err := op.MakeDir(ctx, storage, dir); err != nil && !errs.IsObjectAlreadyExists(err) {
		return err
	}
	var lastErr error
	delay := 3
	attempts := cfg.Retries
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		file := &stream.FileStream{
			Obj: &model.Object{
				Name:     name,
				Size:     int64(len(data)),
				Modified: time.Now(),
			},
			Reader:   bytes.NewReader(data),
			Mimetype: "image/jpeg",
		}
		// overwrite=false 只用于让 NoOverwriteUpload 存储跳过默认的「不覆盖」判断，
		// 不代表本次任务不能写文件：上次中断留下的半成品必须能被替换，
		// 否则失败重试会一直卡在同一个文件上。
		putCtx := ctx
		if !overwrite {
			putCtx = context.WithValue(ctx, conf.SkipNoOverwriteKey, struct{}{})
		}
		if err := op.Put(putCtx, storage, dir, file, nil); err == nil {
			// 刚上传的文件可能还不在目录缓存里；让目录缓存失效，
			// 后续列目录（包括手机端浏览）就能立即看到新图。
			op.Cache.DeleteDirectory(storage, dir)
			log.Infof("[videothumb] 已上传 %s/%s（%d KB）", strings.TrimSuffix(cfg.CacheRoot, "/"),
				strings.TrimPrefix(stdpath.Join(dstDir, name), "/"), len(data)/1024)
			return nil
		} else {
			lastErr = err
		}
		if attempt >= attempts || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(time.Duration(delay) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastErr
		case <-timer.C:
		}
		delay = minInt(delay*3, 60)
	}
	return lastErr
}

// deleteOldSprites 删除同一视频其它网格的旧雪碧图。
func deleteOldSprites(ctx context.Context, storage driver.Driver, dir, base, keep string) {
	entries, err := listCacheEntries(ctx, storage, dir)
	if err != nil {
		return
	}
	for name := range entries {
		if name == keep || !strings.HasSuffix(strings.ToLower(name), ".jpg") {
			continue
		}
		plain, _, _, isSprite := SplitSpriteSuffix(name[:len(name)-4])
		if !isSprite || plain != base {
			continue
		}
		if err := op.Remove(ctx, storage, stdpath.Join(dir, name)); err != nil && !errs.IsObjectNotFound(err) {
			log.Warnf("[videothumb] 删除旧雪碧图 %s 失败: %v", name, err)
		} else {
			log.Infof("[videothumb] 已删除旧雪碧图 %s", name)
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
