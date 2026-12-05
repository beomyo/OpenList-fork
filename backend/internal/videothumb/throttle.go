package videothumb

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
)

var rate115 struct {
	sync.Mutex
	next time.Time
}

// Wait115 当目标是 115 存储时，按 video_thumb_rate_115 限制视频上传的启动速率。
// 其他存储直接返回，不做任何等待。
func Wait115(ctx context.Context, storage driver.Driver, videoName string) {
	cfg := LoadConfig()
	if !cfg.Enabled || cfg.Rate115 <= 0 || !IsVideo(videoName) || !is115Storage(storage) {
		return
	}
	interval := time.Duration(float64(time.Second) / cfg.Rate115)
	if interval <= 0 {
		return
	}
	rate115.Lock()
	now := time.Now()
	start := now
	if rate115.next.After(now) {
		start = rate115.next
	}
	rate115.next = start.Add(interval)
	rate115.Unlock()

	wait := time.Until(start)
	if wait <= 0 {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func is115Storage(storage driver.Driver) bool {
	if storage == nil {
		return false
	}
	name := strings.ToLower(storage.Config().Name)
	if st := storage.GetStorage(); st != nil {
		name += " " + strings.ToLower(st.Driver)
	}
	return strings.Contains(name, "115")
}
