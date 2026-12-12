package task

import (
	"sync"
	"time"
)

// SpeedMeter 估算单个任务的传输速度（字节/秒）。
//
// Update 由传输协程调用（部分驱动的进度回调可能并发），Get 由任务列表接口
// 并发调用，所以全部经互斥锁保护。速度取滑动平均，进度回调过密时丢弃样本；
// 超过 speedIdleReset 没有更新则归零，避免任务卡住后界面一直显示旧速度。
type SpeedMeter struct {
	mu        sync.Mutex
	lastBytes int64
	lastTime  time.Time
	lastSeen  time.Time
	speed     float64
}

const (
	// speedSampleInterval 是两次采样的最小间隔，太密的进度回调直接忽略。
	speedSampleInterval = 200 * time.Millisecond
	// speedIdleReset 是速度归零的空闲时间。
	speedIdleReset = 5 * time.Second
	// speedSmoothing 是滑动平均系数（新样本占比）。
	speedSmoothing = 0.4
)

func NewSpeedMeter() *SpeedMeter {
	return &SpeedMeter{}
}

// Update 记录累计已传输字节数，必须单调递增；回退（重试从头开始）会被忽略，
// 重试时调用方应新建一个 SpeedMeter。
func (m *SpeedMeter) Update(bytes int64) {
	if m == nil {
		return
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSeen = now
	if bytes < m.lastBytes {
		return
	}
	if m.lastTime.IsZero() {
		m.lastTime, m.lastBytes = now, bytes
		return
	}
	elapsed := now.Sub(m.lastTime)
	if elapsed < speedSampleInterval {
		return
	}
	instant := float64(bytes-m.lastBytes) / elapsed.Seconds()
	if m.speed == 0 {
		m.speed = instant
	} else {
		m.speed = m.speed*(1-speedSmoothing) + instant*speedSmoothing
	}
	m.lastTime, m.lastBytes = now, bytes
}

// Get 返回当前速度（字节/秒）。长时间没有更新时返回 0。
func (m *SpeedMeter) Get() float64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastSeen.IsZero() || time.Since(m.lastSeen) > speedIdleReset {
		return 0
	}
	return m.speed
}
