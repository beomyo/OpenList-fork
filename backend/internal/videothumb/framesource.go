package videothumb

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// FrameSource 描述一个可以直接交给 ffmpeg 的视频源。
type FrameSource struct {
	// Input 是 ffmpeg 的 -i 参数：本地路径或 http(s) 地址。
	Input string
	// Header 只有直链方式需要（远程 URL 的认证头）。
	Header http.Header
	// IsRemote 为 true 时把 Header 写进 ffmpeg 参数。
	IsRemote bool
	// Fallback 不为空时表示：直连失败后可用该虚拟路径走本地代理重试。
	Fallback     string
	FallbackSize int64
}

// inputArgs 生成 -i 之前的公共参数（不含 -nostdin）。
func (s FrameSource) inputArgs() []string {
	args := []string{"-hide_banner", "-loglevel", "error"}
	if s.IsRemote && len(s.Header) > 0 {
		var hdr string
		for k, vs := range s.Header {
			for _, v := range vs {
				hdr += k + ": " + v + "\r\n"
			}
		}
		args = append(args, "-headers", hdr)
	}
	return args
}

func parseDurationJSON(stdout []byte) float64 {
	var data struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Duration string `json:"duration"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(stdout, &data); err != nil {
		return 0
	}
	candidates := []string{data.Format.Duration}
	for _, s := range data.Streams {
		candidates = append(candidates, s.Duration)
	}
	for _, c := range candidates {
		if v, err := strconv.ParseFloat(c, 64); err == nil && v > 0 {
			return v
		}
	}
	return 0
}

// ProbeSourceDuration 读取远程/本地视频时长。
func ProbeSourceDuration(ctx context.Context, cfg Config, src FrameSource) (float64, error) {
	ffprobe, err := resolveFFprobe(cfg)
	if err != nil {
		return 0, err
	}
	args := src.inputArgs()
	args = append(args,
		"-show_entries", "format=duration:stream=duration",
		"-of", "json", src.Input)
	stdout, stderr, err := runFFmpeg(ctx, cfg, frameTimeoutSec*time.Second, ffprobe, args...)
	if err != nil {
		// 直连不成（超时/403）且可以回退时，改走本地代理再试一次。
		if src.Fallback != "" {
			if proxyURL, release, perr := OpenProxyURL(ctx, src.Fallback, src.FallbackSize); perr == nil {
				defer release()
				return ProbeSourceDuration(ctx, cfg, FrameSource{Input: proxyURL})
			}
		}
		if isTimeout(err) {
			return 0, videoError("timeout", "读取视频时长超时", err)
		}
		return 0, videoError(classifyFFmpegError(string(stderr)), "ffprobe 失败："+lastLine(string(stderr)), err)
	}
	return parseDurationJSON(stdout), nil
}

// ExtractSourceFrame 从远程/本地视频源抽取指定时间点的第一帧。
func ExtractSourceFrame(ctx context.Context, cfg Config, src FrameSource, timestamp float64, width int) ([]byte, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, err
	}
	pos := strconv.FormatFloat(maxFloat(timestamp, 0), 'f', 3, 64)
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,format=yuvj420p", width, width)
	args := src.inputArgs()
	args = append(args,
		"-nostdin", "-y", "-ss", pos, "-i", src.Input,
		"-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", vf, "-q:v", "3", "-f", "mjpeg", "pipe:1")
	stdout, stderr, err := runFFmpeg(ctx, cfg, frameTimeoutSec*time.Second, ffmpeg, args...)
	if err != nil {
		if isTimeout(err) {
			return nil, videoError("timeout", "抽帧超时", err)
		}
		return nil, videoError(classifyFFmpegError(string(stderr)), "ffmpeg 抽帧失败："+lastLine(string(stderr)), err)
	}
	return validateFrame(stdout)
}

// validateFrame 检查 JPEG 输出是否有效。
func validateFrame(stdout []byte) ([]byte, error) {
	if len(stdout) < 2 || stdout[0] != 0xFF || stdout[1] != 0xD8 {
		return nil, videoError("noframe", "ffmpeg 没有输出任何画面", nil)
	}
	if len(stdout) < minThumbnailBytes {
		return nil, videoError("noframe", "只取到黑屏/空白画面", nil)
	}
	return append([]byte(nil), stdout...), nil
}

// ExtractSourceFrames 并发抽取多个时间点；单帧失败时按脚本的偏移逐步往前重试。
// 个别帧（通常是片尾只有音频）彻底失败时复用相邻帧，不因此作废整张雪碧图。
func ExtractSourceFrames(ctx context.Context, cfg Config, src FrameSource, positions []float64, width, decodeWorkers int, onFrame func(done, total int)) ([][]byte, error) {
	if decodeWorkers < 1 {
		decodeWorkers = 1
	}
	results := make([][]byte, len(positions))
	errs := make([]error, len(positions))
	sem := make(chan struct{}, decodeWorkers)
	var wg sync.WaitGroup
	shifts := parseShifts()
	var done int
	var doneMu sync.Mutex
	for i, pos := range positions {
		wg.Add(1)
		go func(i int, pos float64) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			var lastErr error
			for _, shift := range shifts {
				if ctx.Err() != nil {
					errs[i] = ctx.Err()
					return
				}
				data, err := ExtractSourceFrame(ctx, cfg, src, maxFloat(0, pos+shift), width)
				if err == nil {
					results[i] = data
					if onFrame != nil {
						doneMu.Lock()
						done++
						onFrame(done, len(positions))
						doneMu.Unlock()
					}
					return
				}
				lastErr = err
			}
			errs[i] = lastErr
		}(i, pos)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 失败帧用相邻帧补位；一帧都没成功才算失败。
	var firstErr error
	for i := range results {
		if results[i] != nil {
			continue
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("第 %d 帧（%.2fs）失败：%v", i+1, positions[i], errs[i])
		}
		results[i] = nearestFrame(results, i)
	}
	if allNil(results) {
		return nil, firstErr
	}
	return results, nil
}

func nearestFrame(results [][]byte, i int) []byte {
	for j := i - 1; j >= 0; j-- {
		if results[j] != nil {
			return results[j]
		}
	}
	for j := i + 1; j < len(results); j++ {
		if results[j] != nil {
			return results[j]
		}
	}
	return nil
}

func allNil(results [][]byte) bool {
	for _, r := range results {
		if r != nil {
			return false
		}
	}
	return true
}
