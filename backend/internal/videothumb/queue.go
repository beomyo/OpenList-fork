package videothumb

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

var (
	queueOnce    sync.Once
	queueStarted atomic.Bool
	jobQueue     chan *Job
	// pendingSlots 与 jobQueue 容量一致：每个位置对应一个「已保留本地副本、
	// 尚未处理完」的缩略图任务。复制流程必须先拿到位置才开始本地缓存，
	// 拿不到就改为直接复制，避免复制 worker 被较慢的缩略图生成拖住。
	pendingSlots chan struct{}
)

// queueDepth 返回后台队列深度：与脚本一致，最多堆积 image_workers * 3 个视频。
func queueDepth(cfg Config) int {
	workers := cfg.ImageWorkers
	if workers < 1 {
		workers = 1
	}
	return workers * 3
}

func startQueue(cfg Config) {
	queueOnce.Do(func() {
		workers := cfg.ImageWorkers
		if workers < 1 {
			workers = 1
		}
		depth := queueDepth(cfg)
		jobQueue = make(chan *Job, depth)
		pendingSlots = make(chan struct{}, depth)
		for i := 0; i < workers; i++ {
			go worker(i + 1)
		}
		cleanupStaleTemps()
		queueStarted.Store(true)
		log.Infof("[videothumb] 后台图片队列已启动（%d 个 worker，最多排队 %d 个）", workers, depth)
	})
}

// ensureQueue 后台队列尚未启动时按当前设置启动（正常由 videothumb.Start 在启动阶段完成）。
func ensureQueue() {
	if !queueStarted.Load() {
		startQueue(LoadConfig())
	}
}

// Acquire 预留一个缩略图处理位置。必须在开始保留本地视频副本之前调用。
//
// 返回 false 表示队列已满：调用方应改为直接复制，不要等待。缩略图生成比复制慢得多，
// 在这里阻塞会把复制 worker 一起卡住，导致所有后续任务排队。
// 缺的缩略图之后由待补清单（或「文件夹刮削」）补齐。
func Acquire() bool {
	ensureQueue()
	select {
	case pendingSlots <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release 归还 Acquire 预留的位置。只有在任务没有成功入队时才需要调用；
// 入队成功后由 worker 在处理完时归还。
func Release() {
	<-pendingSlots
}

// Enqueue 提交处理任务。调用方必须已经通过 Acquire 拿到位置。
//
// 每个位置对应至多一个排队中的任务，而队列容量等于位置数，
// 所以这里的发送一定有空间，不会阻塞复制流程。
func Enqueue(job *Job) {
	if job == nil {
		return
	}
	ensureQueue()
	jobQueue <- job
}

func worker(id int) {
	for job := range jobQueue {
		func() {
			defer Release()
			if !job.KeepLocal {
				defer os.Remove(job.LocalPath)
			}
			defer func() {
				if r := recover(); r != nil {
					log.Errorf("[videothumb] worker #%d 处理 %s 时崩溃: %v", id, job.VideoName, r)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			defer cancel()
			if err := Process(ctx, job); err != nil {
				log.Warnf("[videothumb] %s：生成失败（%v），稍后自动重试", job.VideoName, err)
				// 临时副本会被删除；如果 LocalPath 是存储中的真实文件则仍然可用。
				// 记进补生成清单，优先用本地文件重试，没有本地路径时再从目标回读。
				if job.KeepLocal && job.LocalPath != "" {
					// 本机存储的真实文件仍然可用，下次重试继续直读，避免回读目标。
					Pending().AddWithLocal(job.DstVideoPath, job.DstDir, job.LocalPath, true)
				} else {
					Pending().Add(job.DstVideoPath, job.DstDir)
				}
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
