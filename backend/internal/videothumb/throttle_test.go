package videothumb

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestIsThrottleError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{videoError("ratelimited", "x", nil), true},
		{videoError("server", "x", nil), true},
		{errors.New("HTTP status code: 503"), true},
		{errors.New("403 Forbidden"), true},
		{errors.New("too many requests"), true},
		{videoError("noframe", "x", nil), false},
		{errors.New("connection refused"), false},
	}
	for _, tc := range cases {
		if got := IsThrottleError(tc.err); got != tc.want {
			t.Errorf("IsThrottleError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// 暂停后不会自动解除（等待手动继续），ResumeScan 才放行。
func TestThrottlePauseAndManualResume(t *testing.T) {
	r := &scanRunner{
		opts:     ScanOptions{ThrottleRetryMinutes: 0},
		resumeCh: make(chan struct{}, 1),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r.reportThrottle(ctx, errors.New("403 Forbidden"))
	if st := r.State(); !st.Paused || st.Throttled != 1 {
		t.Fatalf("期望暂停且限流计数为 1，得到 %+v", st)
	}
	done := make(chan bool, 1)
	go func() { done <- r.waitWhilePaused(ctx) }()
	select {
	case <-done:
		t.Fatal("暂停期间不应返回")
	case <-time.After(1500 * time.Millisecond):
	}
	if !r.ResumeScan() {
		t.Fatal("ResumeScan 应返回 true")
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("继续后应返回 true")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("继续后 waitWhilePaused 未返回")
	}
}

// 配置重试分钟数时，到点自动解除暂停。
func TestThrottleAutoResume(t *testing.T) {
	r := &scanRunner{
		opts:     ScanOptions{ThrottleRetryMinutes: 0.01}, // 0.6 秒
		resumeCh: make(chan struct{}, 1),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.reportThrottle(ctx, errors.New("429 too many requests"))
	if !r.State().Paused {
		t.Fatal("应处于暂停状态")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !r.State().Paused {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("到点后应自动解除暂停")
}
