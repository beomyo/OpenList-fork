package task

import (
	"io"
	"strings"
	"testing"
	"time"
)

func TestSpeedMeterIgnoresBackwardsBytes(t *testing.T) {
	m := NewSpeedMeter()
	m.Update(100)
	if got := m.Get(); got != 0 {
		t.Fatalf("first sample must not produce speed, got %f", got)
	}
	// 回退（重试从头开始）不应产生负速度。
	m.Update(50)
	if got := m.Get(); got < 0 {
		t.Fatalf("backwards bytes produced negative speed %f", got)
	}
}

func TestSpeedMeterReportsZeroWhenIdle(t *testing.T) {
	m := NewSpeedMeter()
	m.lastTime = time.Now().Add(-time.Minute)
	m.lastSeen = time.Now().Add(-time.Minute)
	m.lastBytes = 0
	m.speed = 1024
	if got := m.Get(); got != 0 {
		t.Fatalf("idle meter should report 0, got %f", got)
	}
}

func TestTaskExtensionSpeedAndProgress(t *testing.T) {
	var ext TaskExtension
	ext.ResetTransferStats()
	ext.SetProgressBytes(512, 1024)
	if got := ext.GetDoneBytes(); got != 512 {
		t.Fatalf("done bytes = %d, want 512", got)
	}
	if got := ext.GetProgress(); got != 50 {
		t.Fatalf("progress = %f, want 50", got)
	}
	// 总大小未知时只统计字节，不改进度。
	ext.SetProgressBytes(700, 0)
	if got := ext.GetProgress(); got != 50 {
		t.Fatalf("progress changed with unknown total: %f", got)
	}
	if got := ext.GetDoneBytes(); got != 700 {
		t.Fatalf("done bytes = %d, want 700", got)
	}
}

func TestCountingFileStreamerCountsReads(t *testing.T) {
	stream := &fakeStreamer{Reader: strings.NewReader("0123456789")}
	var calls []int64
	counted := NewCountingFileStreamer(stream, 10, func(done, total int64) {
		if total != 10 {
			t.Fatalf("total = %d, want 10", total)
		}
		calls = append(calls, done)
	})
	data, err := io.ReadAll(counted)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "0123456789" {
		t.Fatalf("data = %q", data)
	}
	if len(calls) == 0 || calls[len(calls)-1] != 10 {
		t.Fatalf("final reported bytes = %v, want 10", calls)
	}
}
