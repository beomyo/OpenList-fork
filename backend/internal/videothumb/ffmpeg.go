package videothumb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
)

// Start 初始化全局 ffmpeg 并发上限和后台图片队列。
func Start() {
	cfg := LoadConfig()
	initFFmpegSem(cfg.FFmpegWorkers)
	startQueue(cfg)
	startPendingWorker()
}

func resolveFFmpeg(cfg Config) (string, error) {
	return resolveTool(cfg.FFmpeg, conf.TranscodeFFmpegPath, "ffmpeg")
}

func resolveFFprobe(cfg Config) (string, error) {
	return resolveTool(cfg.FFprobe, conf.TranscodeFFprobePath, "ffprobe")
}

// ResolveFFmpeg 供文件夹刮削复用同一套路径查找逻辑。
func ResolveFFmpeg(cfg Config) (string, error) { return resolveFFmpeg(cfg) }

// ResolveFFprobe 供文件夹刮削复用同一套路径查找逻辑。
func ResolveFFprobe(cfg Config) (string, error) { return resolveFFprobe(cfg) }

func resolveTool(explicit, settingKey, name string) (string, error) {
	if explicit != "" {
		if p, err := exec.LookPath(explicit); err == nil {
			return p, nil
		}
		if st, err := os.Stat(explicit); err == nil && !st.IsDir() {
			return explicit, nil
		}
		return "", fmt.Errorf("指定的 %s 路径不存在：%s", name, explicit)
	}
	exe := name
	if filepath.Separator == '\\' {
		exe += ".exe"
	}
	// 随程序分发的工具优先。
	if self, err := executablePath(); err == nil {
		dir := filepath.Dir(self)
		for _, p := range []string{
			filepath.Join(dir, exe),
			filepath.Join(dir, "tools", exe),
			filepath.Join(dir, "bin", exe),
		} {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if v := strings.TrimSpace(setting.GetStr(settingKey)); v != "" && v != name {
		if p, err := exec.LookPath(v); err == nil {
			return p, nil
		}
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			return v, nil
		}
	}
	for _, dir := range []string{
		filepath.Join("ffmpeg", "bin"),
		`D:\Program Files\Environment\ffmpeg\bin`,
		`C:\ffmpeg\bin`,
		`C:\Program Files\ffmpeg\bin`,
	} {
		p := filepath.Join(dir, exe)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("找不到 %s，请在「视频缩略图」设置或转码设置中指定路径", name)
}

// ProbeDuration 用 ffprobe 读取本地视频时长（秒）。
func ProbeDuration(ctx context.Context, cfg Config, path string) (float64, error) {
	ffprobe, err := resolveFFprobe(cfg)
	if err != nil {
		return 0, err
	}
	stdout, stderr, err := runFFmpeg(ctx, cfg, frameTimeoutSec*time.Second, ffprobe,
		"-v", "error", "-hide_banner", "-show_entries", "format=duration:stream=duration",
		"-of", "json", path)
	if err != nil {
		if isTimeout(err) {
			return 0, videoError("timeout", "读取视频时长超时", err)
		}
		return 0, videoError(classifyFFmpegError(string(stderr)), "ffprobe 失败："+lastLine(string(stderr)), err)
	}
	var data struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Duration string `json:"duration"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(stdout, &data); err != nil {
		return 0, nil
	}
	candidates := []string{data.Format.Duration}
	for _, s := range data.Streams {
		candidates = append(candidates, s.Duration)
	}
	for _, c := range candidates {
		if v, err := strconv.ParseFloat(c, 64); err == nil && v > 0 {
			return v, nil
		}
	}
	return 0, nil
}

// ExtractFrame 从本地文件抽取一帧，宽度上限为 width。
func ExtractFrame(ctx context.Context, cfg Config, path string, timestamp float64, width int) ([]byte, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, err
	}
	pos := strconv.FormatFloat(maxFloat(timestamp, 0), 'f', 3, 64)
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,format=yuvj420p", width, width)
	stdout, stderr, err := runFFmpeg(ctx, cfg, frameTimeoutSec*time.Second, ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-ss", pos, "-i", path,
		"-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", vf, "-q:v", "3", "-f", "mjpeg", "pipe:1")
	if err != nil {
		if isTimeout(err) {
			return nil, videoError("timeout", "抽帧超时", err)
		}
		return nil, videoError(classifyFFmpegError(string(stderr)), "ffmpeg 抽帧失败："+lastLine(string(stderr)), err)
	}
	if len(stdout) < 2 || stdout[0] != 0xFF || stdout[1] != 0xD8 {
		return nil, videoError("noframe", "ffmpeg 没有输出任何画面", nil)
	}
	if len(stdout) < minThumbnailBytes {
		return nil, videoError("noframe", "只取到黑屏/空白画面", nil)
	}
	return append([]byte(nil), stdout...), nil
}

// ExtractFrames 并发抽取多个时间点；某个点失败时会按脚本的偏移逐步往前重试。
func ExtractFrames(ctx context.Context, cfg Config, path string, positions []float64, width, decodeWorkers int) ([][]byte, error) {
	if decodeWorkers < 1 {
		decodeWorkers = 1
	}
	results := make([][]byte, len(positions))
	errs := make([]error, len(positions))
	sem := make(chan struct{}, decodeWorkers)
	var wg sync.WaitGroup
	shifts := parseShifts()
	for i, pos := range positions {
		wg.Add(1)
		go func(i int, pos float64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var lastErr error
			for _, shift := range shifts {
				if err := ctx.Err(); err != nil {
					errs[i] = err
					return
				}
				data, err := ExtractFrame(ctx, cfg, path, maxFloat(0, pos+shift), width)
				if err == nil {
					results[i] = data
					return
				}
				lastErr = err
			}
			errs[i] = fmt.Errorf("第 %d 帧（%.2fs）失败：%v", i+1, pos, lastErr)
		}(i, pos)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}

func parseShifts() []float64 {
	parts := strings.Split(retryShifts, ",")
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		if v, err := strconv.ParseFloat(strings.TrimSpace(p), 64); err == nil {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		out = []float64{0}
	}
	return out
}

// ComposeSprite 把多帧 JPEG 拼成一张雪碧图，超过 1MB 时自动降质量/缩小。
func ComposeSprite(ctx context.Context, cfg Config, frames [][]byte, cols, rows int) ([]byte, error) {
	return ComposeSpriteFromFrames(ctx, cfg, frames, cols, rows)
}

// IsCanceled 判断错误是否来自任务取消。
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}
