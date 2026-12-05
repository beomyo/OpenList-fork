package videothumb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

// VideoError 表示可分类的视频处理错误。
type VideoError struct {
	Reason  string
	Message string
	Err     error
}

func (e *VideoError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Reason
}

func (e *VideoError) Unwrap() error { return e.Err }

func videoError(reason, message string, err error) *VideoError {
	return &VideoError{Reason: reason, Message: message, Err: err}
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	// exec.CommandContext 因超时被杀时返回的是 "signal: killed"，不带 DeadlineExceeded。
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "signal: killed") || strings.Contains(s, "context deadline exceeded")
}

var (
	ffmpegSemOnce sync.Once
	ffmpegSem     chan struct{}
)

func initFFmpegSem(workers int) {
	ffmpegSemOnce.Do(func() {
		if workers < 1 {
			workers = 1
		}
		ffmpegSem = make(chan struct{}, workers)
	})
}

func acquireFFmpeg(cfg Config) func() {
	initFFmpegSem(cfg.FFmpegWorkers)
	ffmpegSem <- struct{}{}
	return func() { <-ffmpegSem }
}

func runFFmpeg(ctx context.Context, cfg Config, timeout time.Duration, path string, args ...string) ([]byte, []byte, error) {
	release := acquireFFmpeg(cfg)
	defer release()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path, args...)
	var stdout, stderr limitedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// limitedBuffer 是一个有上限的缓冲区，超出的输出直接丢弃，避免异常的
// ffmpeg 输出把内存撑爆（抽帧输出正常只有几十 KB）。
type limitedBuffer struct {
	data    []byte
	maxSize int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.maxSize <= 0 {
		b.maxSize = 8 << 20
	}
	if remain := b.maxSize - len(b.data); remain > 0 {
		if len(p) > remain {
			b.data = append(b.data, p[:remain]...)
		} else {
			b.data = append(b.data, p...)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.data }

// ComposeSpriteFromFiles 把一组 JPEG 文件按 cols x rows 拼成一张雪碧图。
// 超过 maxSpriteBytes 时依次降质量、再缩小尺寸，返回体积最小的那张。
func ComposeSpriteFromFiles(ctx context.Context, cfg Config, files []string, cols, rows int) ([]byte, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, err
	}
	if len(files) != cols*rows {
		return nil, videoError("noframe", fmt.Sprintf("雪碧图帧数不匹配：需要 %d，实际 %d", cols*rows, len(files)), nil)
	}
	tmpdir, err := os.MkdirTemp(conf.Conf.TempDir, "openlist-vthumb-sprite-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpdir)
	// 统一复制成 f%03d.jpg，避免非 ASCII 文件名和 % 字符影响 ffmpeg 的序列解析。
	for i, src := range files {
		dst := filepath.Join(tmpdir, fmt.Sprintf("f%03d.jpg", i+1))
		if err := copyFile(src, dst); err != nil {
			return nil, err
		}
	}
	return composeSpriteFiles(ctx, cfg, ffmpeg, tmpdir, cols, rows)
}

// ComposeSpriteFromFrames 把内存里的 JPEG 帧拼成一张雪碧图。
func ComposeSpriteFromFrames(ctx context.Context, cfg Config, frames [][]byte, cols, rows int) ([]byte, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, err
	}
	if len(frames) != cols*rows {
		return nil, videoError("noframe", fmt.Sprintf("雪碧图帧数不匹配：需要 %d，实际 %d", cols*rows, len(frames)), nil)
	}
	tmpdir, err := os.MkdirTemp(conf.Conf.TempDir, "openlist-vthumb-sprite-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpdir)
	for i, frame := range frames {
		if err := os.WriteFile(filepath.Join(tmpdir, fmt.Sprintf("f%03d.jpg", i+1)), frame, 0o600); err != nil {
			return nil, err
		}
	}
	return composeSpriteFiles(ctx, cfg, ffmpeg, tmpdir, cols, rows)
}

func composeSpriteFiles(ctx context.Context, cfg Config, ffmpeg, tmpdir string, cols, rows int) ([]byte, error) {
	output := filepath.Join(tmpdir, "sprite.jpg")
	encode := func(quality int, scale float64) ([]byte, error) {
		vf := fmt.Sprintf("tile=%dx%d:margin=0:padding=0", cols, rows)
		if scale > 0 && scale < 1 {
			vf += fmt.Sprintf(",scale=trunc(iw*%.3f/2)*2:trunc(ih*%.3f/2)*2", scale, scale)
		}
		_, stderr, err := runFFmpeg(ctx, cfg, composeTimeoutSec*time.Second, ffmpeg,
			"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
			"-framerate", "1", "-start_number", "1",
			"-i", filepath.Join(tmpdir, "f%03d.jpg"),
			"-vf", vf, "-frames:v", "1", "-q:v", strconv.Itoa(quality), output)
		if err != nil {
			if isTimeout(err) {
				return nil, videoError("timeout", "拼接雪碧图超时", err)
			}
			return nil, videoError("noframe", "拼接雪碧图失败："+lastLine(string(stderr)), err)
		}
		data, err := os.ReadFile(output)
		if err != nil {
			return nil, err
		}
		if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
			return nil, videoError("noframe", "拼接雪碧图没有返回 JPEG", nil)
		}
		return data, nil
	}

	var best []byte
	for _, q := range []int{3, 5, 7, 10, 15, 22} {
		data, err := encode(q, 0)
		if err != nil {
			return nil, err
		}
		if best == nil || len(data) < len(best) {
			best = data
		}
		if len(data) <= maxSpriteBytes {
			return data, nil
		}
	}
	ratio := 0.8
	for ratio >= 0.05 {
		data, err := encode(8, ratio)
		if err != nil {
			return nil, err
		}
		if len(data) < len(best) {
			best = data
		}
		if len(data) <= maxSpriteBytes {
			return data, nil
		}
		ratio *= 0.8
	}
	return best, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func classifyFFmpegError(text string) string {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout") || strings.Contains(lower, "超时"):
		return "timeout"
	case strings.Contains(lower, "invalid data found"),
		strings.Contains(lower, "moov atom not found"),
		strings.Contains(lower, "could not find codec"),
		strings.Contains(lower, "does not contain any video"),
		strings.Contains(lower, "error while decoding"),
		strings.Contains(lower, "unsupported codec"),
		strings.Contains(lower, "decoder not found"):
		return "noframe"
	case strings.Contains(lower, "403") || strings.Contains(lower, "forbidden") || strings.Contains(lower, "access denied"):
		return "forbidden"
	case strings.Contains(lower, "no such file") || strings.Contains(lower, "does not exist") || strings.Contains(lower, "404"):
		return "notfound"
	default:
		return "unknown"
	}
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) == 0 {
		return "ffmpeg 返回非零退出码"
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 300 {
		last = last[:300]
	}
	if last == "" {
		return "ffmpeg 返回非零退出码"
	}
	return last
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
