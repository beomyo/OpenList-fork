package videothumb

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

// fileReader 从本地文件读取，用来模拟 range 读取。
type fileReader struct {
	path string
	size int64
}

func (f *fileReader) read(ctx context.Context, offset, length int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if length < 0 {
		length = f.size - offset
	}
	data := make([]byte, length)
	fh, err := os.Open(f.path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	n, err := fh.ReadAt(data, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return data[:n], nil
}

func makeVideo(t *testing.T, ffmpeg, name string, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, name)
	base := []string{"-hide_banner", "-loglevel", "error", "-y"}
	cmd := exec.Command(ffmpeg, append(append(base, args...), out)...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("生成测试视频失败: %v %s", err, b)
	}
	return out
}

func testConfig(t *testing.T) (Config, string) {
	ffmpeg, ffprobe := findTools(t)
	conf.Conf = &conf.Config{TempDir: t.TempDir()}
	return Config{Enabled: true, Width: 320, DecodeWorkers: 2, FFmpegWorkers: 4, FFmpeg: ffmpeg, FFprobe: ffprobe}, ffmpeg
}

// MP4 索引快速路径：解析 moov、计算字节范围、稀疏文件本地抽帧。
func TestMP4IndexFastPath(t *testing.T) {
	cfg, ffmpeg := testConfig(t)
	// 10 秒，25 帧雪碧图；用足够长的视频让索引有意义。
	video := makeVideo(t, ffmpeg, "test.mp4",
		"-f", "lavfi", "-i", "testsrc=duration=120:size=320x240:rate=10",
		"-pix_fmt", "yuv420p", "-g", "25")
	st, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	r := &fileReader{path: video, size: st.Size()}
	idx, err := prepareMP4Index(context.Background(), r, st.Size())
	if err != nil {
		t.Fatalf("prepareMP4Index: %v", err)
	}
	if idx.duration < 119 || idx.duration > 121 {
		t.Fatalf("时长 = %.1f", idx.duration)
	}
	positions := SpritePositions(idx.duration, 25)
	frames, err := idx.extractSpriteFrames(context.Background(), cfg, r, positions, 320, 2)
	if err != nil {
		t.Fatalf("extractSpriteFrames: %v", err)
	}
	if len(frames) != 25 {
		t.Fatalf("帧数 = %d", len(frames))
	}
	for i, f := range frames {
		if len(f) < 1000 || f[0] != 0xFF || f[1] != 0xD8 {
			t.Fatalf("第 %d 帧无效（%d 字节）", i, len(f))
		}
	}
	sprite, err := ComposeSpriteFromFrames(context.Background(), cfg, frames, 5, 5)
	if err != nil || len(sprite) < 1000 {
		t.Fatalf("拼接雪碧图 = %d, %v", len(sprite), err)
	}
}

// MP4 索引遇到非 MP4 时应返回 fastPathError，供调用方回退。
func TestMP4IndexRejectsNonMP4(t *testing.T) {
	_, ffmpeg := testConfig(t)
	video := makeVideo(t, ffmpeg, "test.ts",
		"-f", "lavfi", "-i", "testsrc=duration=5:size=320x240:rate=10",
		"-pix_fmt", "yuv420p", "-f", "mpegts")
	st, _ := os.Stat(video)
	r := &fileReader{path: video, size: st.Size()}
	_, err := prepareMP4Index(context.Background(), r, st.Size())
	if err == nil || !isFastPathUnavailable(err) {
		t.Fatalf("期望 fastPathError，得到 %v", err)
	}
}

// TS 窗口快速路径：按包长估算窗口并本地解关键帧。
func TestTSWindowFastPath(t *testing.T) {
	cfg, ffmpeg := testConfig(t)
	video := makeVideo(t, ffmpeg, "test.ts",
		"-f", "lavfi", "-i", "testsrc=duration=120:size=320x240:rate=10",
		"-pix_fmt", "yuv420p", "-f", "mpegts", "-g", "25")
	st, _ := os.Stat(video)
	r := &fileReader{path: video, size: st.Size()}
	packet, err := detectTSPacket(context.Background(), r, st.Size())
	if err != nil || packet != 188 {
		t.Fatalf("包长 = %d, %v", packet, err)
	}
	duration := 120.0
	positions := SpritePositions(duration, 10)
	frames, err := extractTSFrames(context.Background(), cfg, r, st.Size(), duration, positions, packet, 320)
	if err != nil {
		t.Fatalf("extractTSFrames: %v", err)
	}
	if len(frames) != 10 {
		t.Fatalf("帧数 = %d", len(frames))
	}
	for i, f := range frames {
		if len(f) < 800 || f[0] != 0xFF || f[1] != 0xD8 {
			t.Fatalf("第 %d 帧无效（%d 字节）", i, len(f))
		}
	}
}

// AVI(DV) 快速路径：识别 DV 编码、窗口找 00db 帧并本地解码。
func TestAVIDVFastPath(t *testing.T) {
	cfg, ffmpeg := testConfig(t)
	video := makeVideo(t, ffmpeg, "test.avi",
		"-f", "lavfi", "-i", "testsrc=duration=60:size=720x480:rate=30000/1001",
		"-pix_fmt", "yuv422p", "-c:v", "dvvideo", "-f", "avi")
	st, _ := os.Stat(video)
	r := &fileReader{path: video, size: st.Size()}
	info, err := prepareAVIInfo(context.Background(), r, st.Size(), map[string]bool{})
	if err != nil {
		t.Fatalf("prepareAVIInfo: %v", err)
	}
	if !info.isDV {
		t.Fatalf("未识别为 DV: %+v", info)
	}
	if info.duration < 59 || info.duration > 61 {
		t.Fatalf("时长 = %.1f", info.duration)
	}
	positions := SpritePositions(info.duration, 5)
	frames, err := extractDVFrames(context.Background(), cfg, r, st.Size(), info.duration, positions, info, 320)
	if err != nil {
		t.Fatalf("extractDVFrames: %v", err)
	}
	for i, f := range frames {
		if len(f) < 800 || f[0] != 0xFF || f[1] != 0xD8 {
			t.Fatalf("第 %d 帧无效（%d 字节）", i, len(f))
		}
	}
}

// AVI 非 DV 编码应回退（返回 fastPathError）。
func TestAVIRejectsNonDV(t *testing.T) {
	_, ffmpeg := testConfig(t)
	video := makeVideo(t, ffmpeg, "test.avi",
		"-f", "lavfi", "-i", "testsrc=duration=5:size=320x240:rate=10",
		"-pix_fmt", "yuv420p", "-c:v", "mpeg4", "-f", "avi")
	st, _ := os.Stat(video)
	r := &fileReader{path: video, size: st.Size()}
	_, err := prepareAVIInfo(context.Background(), r, st.Size(), map[string]bool{})
	if err == nil || !isFastPathUnavailable(err) {
		t.Fatalf("期望 fastPathError，得到 %v", err)
	}
}
