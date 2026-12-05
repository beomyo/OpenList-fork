package videothumb

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestDurationFromName(t *testing.T) {
	cases := []struct {
		name string
		want float64
	}{
		{"00.10.00_vid.mp4", 600},
		{"01.02.03_vid.mp4", 3723},
		{"vid.mp4", 0},
		{"2024.01.02_vid.mp4", 0},
		{"00.60.00_vid.mp4", 0},
	}
	for _, tc := range cases {
		if got := DurationFromName(tc.name); got != tc.want {
			t.Errorf("DurationFromName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFramePlan(t *testing.T) {
	cases := []struct {
		duration   float64
		cols, rows int
		frames     int
	}{
		{10, 5, 1, 5},
		{29.9, 5, 1, 5},
		{30, 5, 2, 10},
		{59.9, 5, 2, 10},
		{60, 5, 3, 15},
		{90, 5, 4, 20},
		{120, 5, 5, 25},
		{149.9, 5, 5, 25},
		{150, 5, 5, 25},
		{600, 5, 5, 25},
	}
	for _, tc := range cases {
		c, r, f := FramePlan(tc.duration)
		if c != tc.cols || r != tc.rows || f != tc.frames {
			t.Errorf("FramePlan(%v) = %d,%d,%d want %d,%d,%d", tc.duration, c, r, f, tc.cols, tc.rows, tc.frames)
		}
	}
}

func TestCacheNames(t *testing.T) {
	if got := ThumbnailName("vid.mp4", 600); got != "00.10.00_vid.mp4.jpg" {
		t.Errorf("ThumbnailName = %q", got)
	}
	if got := SpriteName("vid.mp4", 600, 5); got != "00.10.00_vid.mp4~5x5.jpg" {
		t.Errorf("SpriteName = %q", got)
	}
	if got := ThumbnailName("00.10.00_vid.mp4", 600); got != "00.10.00_vid.mp4.jpg" {
		t.Errorf("prefixed ThumbnailName = %q", got)
	}
}

func TestMirrorDir(t *testing.T) {
	got, err := MirrorDir("/UC/cache", "/115/Pack From Shared/temp")
	if err != nil || got != "/UC/cache/115/Pack From Shared/temp" {
		t.Errorf("MirrorDir = %q, %v", got, err)
	}
	if _, err := MirrorDir("/UC/cache", "/UC/cache/x"); err == nil {
		t.Error("destination inside cache root should fail")
	}
}

func TestExistsNonzero(t *testing.T) {
	entries := map[string]int64{"a.jpg": 10, "b.jpg": 0, "c.jpg": -1}
	if !existsNonzero(entries, "a.jpg") || existsNonzero(entries, "b.jpg") || !existsNonzero(entries, "c.jpg") {
		t.Errorf("existsNonzero mismatch: %v", entries)
	}
}

func TestGenerateFromRealFile(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		if _, statErr := os.Stat(`D:\Program Files\Environment\ffmpeg\bin\ffmpeg.exe`); statErr != nil {
			t.Skip("ffmpeg 不可用")
		}
		ffmpeg = `D:\Program Files\Environment\ffmpeg\bin\ffmpeg.exe`
	}
	ffprobe := filepath.Join(filepath.Dir(ffmpeg), "ffprobe.exe")
	if _, err := os.Stat(ffprobe); err != nil {
		if p, lookErr := exec.LookPath("ffprobe"); lookErr == nil {
			ffprobe = p
		} else {
			t.Skip("ffprobe 不可用")
		}
	}
	dir := t.TempDir()
	conf.Conf = &conf.Config{TempDir: dir}
	video := filepath.Join(dir, "test.mp4")
	cmd := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=40:size=320x240:rate=10",
		"-pix_fmt", "yuv420p", video)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("生成测试视频失败: %v %s", err, out)
	}
	cfg := Config{Enabled: true, Width: 320, DecodeWorkers: 2, FFmpegWorkers: 4, Retries: 1, FFmpeg: ffmpeg, FFprobe: ffprobe}
	ctx := context.Background()
	duration, err := ProbeDuration(ctx, cfg, video)
	if err != nil || duration < 39 || duration > 41 {
		t.Fatalf("ProbeDuration = %v, %v", duration, err)
	}
	cols, rows, count := FramePlan(duration)
	if cols != 5 || rows != 2 || count != 10 {
		t.Fatalf("FramePlan = %d %d %d", cols, rows, count)
	}
	frames, err := ExtractFrames(ctx, cfg, video, SpritePositions(duration, count), 320, 2)
	if err != nil || len(frames) != 10 {
		t.Fatalf("ExtractFrames = %d, %v", len(frames), err)
	}
	sprite, err := ComposeSprite(ctx, cfg, frames, cols, rows)
	if err != nil || len(sprite) < 1000 {
		t.Fatalf("ComposeSprite = %d bytes, %v", len(sprite), err)
	}
	t.Logf("duration=%.2fs sprite=%d bytes rows=%d", duration, len(sprite), rows)
}
