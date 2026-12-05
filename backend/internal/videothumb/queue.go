package videothumb

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

var (
	queueOnce sync.Once
	jobQueue  chan *Job
)

func startQueue(cfg Config) {
	queueOnce.Do(func() {
		workers := cfg.ImageWorkers
		if workers < 1 {
			workers = 1
		}
		// 与脚本一致：最多堆积 image_workers * 3 个待处理视频。
		jobQueue = make(chan *Job, workers*3)
		for i := 0; i < workers; i++ {
			go worker(i + 1)
		}
		cleanupStaleTemps()
		log.Infof("[videothumb] 后台图片队列已启动（%d 个 worker）", workers)
	})
}

// Enqueue 提交处理任务；队列满时阻塞，形成与脚本一致的背压。
func Enqueue(job *Job) {
	if job == nil {
		return
	}
	startQueue(LoadConfig())
	jobQueue <- job
}

func worker(id int) {
	for job := range jobQueue {
		func() {
			defer os.Remove(job.LocalPath)
			defer func() {
				if r := recover(); r != nil {
					log.Errorf("[videothumb] worker #%d 处理 %s 时崩溃: %v", id, job.VideoName, r)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			defer cancel()
			if err := Process(ctx, job); err != nil {
				log.Warnf("[videothumb] %s：生成失败（%v）", job.VideoName, err)
			}
		}()
	}
}

// cleanupStaleTemps 清理上次异常退出时残留的本地视频副本。
func cleanupStaleTemps() {
	dir := conf.Conf.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	count := 0
	prefix := strings.TrimSuffix(temporaryPattern, "*")
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), prefix) {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil && info.ModTime().Before(cutoff) {
			if os.Remove(path) == nil {
				count++
			}
		}
		return nil
	})
	if count > 0 {
		log.Infof("[videothumb] 已清理 %d 个残留临时文件", count)
	}
}
