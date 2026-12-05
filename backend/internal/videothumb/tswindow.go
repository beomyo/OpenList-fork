package videothumb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ---------------------------------------------------------------------------
// TS/M2TS 数据窗口快速路径
//
// MPEG-TS 没有索引，ffmpeg 对远程 TS 做 -ss 只能从头顺序读。这里按码率估算每个
// 时间点的字节位置，只读前后几秒的窗口（8–32MB），窗口按包边界对齐后本地解出
// 第一个关键帧。TS 包之间没有依赖，窗口可以独立解码。位置按码率估算，实际帧可能
// 比目标早几秒，对雪碧图没有影响。
// ---------------------------------------------------------------------------

const (
	tsDetectBytes    = 4096
	tsWindowSeconds  = 5.0
	tsWindowMin      = 8 << 20
	tsWindowMax      = 32 << 20
	tsWindowWorkers  = 2
	tsWindowAttempts = 3
	tsDecodeTimeout  = 60.0
	tsMinJPEGBytes   = 800
)

// tsPacketSize 根据同步头 0x47 判断包长：188(TS) / 192(M2TS) / 204(TS+FEC)。
// 不是 TS 返回 0。
func tsPacketSize(head []byte) int {
	for _, packet := range []int{188, 192, 204} {
		base := 0
		if packet == 192 {
			base = 4
		}
		if len(head) < base+packet*8 {
			continue
		}
		if head[base] != 0x47 {
			continue
		}
		ok := true
		for offset := base + packet; offset < len(head)-packet; offset += packet {
			if head[offset] != 0x47 {
				ok = false
				break
			}
		}
		if ok {
			return packet
		}
	}
	return 0
}

// detectTSPacket 读文件头判断是否 TS；不是 TS 返回 0，读失败返回错误。
func detectTSPacket(ctx context.Context, r reader, fileSize int64) (int, error) {
	if fileSize < 4096 {
		return 0, nil
	}
	head, err := r.read(ctx, 0, min64(tsDetectBytes, fileSize))
	if err != nil {
		return 0, err
	}
	return tsPacketSize(head), nil
}

// tsWindowRange 估算时间点对应的字节窗口，起点对齐到 TS 包边界。
func tsWindowRange(fileSize int64, duration, position float64, window int64, packet int) (int64, int64) {
	ratio := 0.0
	if duration > 0 {
		ratio = minFloat(maxFloat(position/duration, 0), 0.999)
	}
	offset := int64(float64(fileSize) * ratio)
	start := offset - window/2
	if start+window > fileSize {
		start = fileSize - window
	}
	if start < 0 {
		start = 0
	}
	start -= start % int64(packet)
	length := window
	if start+length > fileSize {
		length = fileSize - start
	}
	length -= length % int64(packet)
	return start, length
}

// extractTSFrames 通过数据窗口取回全部帧。
func extractTSFrames(ctx context.Context, cfg Config, r reader, fileSize int64, duration float64, positions []float64, packet, cellWidth int) ([][]byte, error) {
	if duration <= 0 {
		return nil, fastPathUnavailable("时长为零")
	}
	byteRate := float64(fileSize) / duration
	window := int64(byteRate * tsWindowSeconds)
	if window < tsWindowMin {
		window = tsWindowMin
	}
	if window > tsWindowMax {
		window = tsWindowMax
	}
	window -= window % int64(packet)
	if window < int64(packet)*16 {
		return nil, fastPathUnavailable("数据窗口太小")
	}

	tmpdir, err := os.MkdirTemp(tempRoot(), temporaryPrefix+"ts-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpdir)

	frames := make([][]byte, len(positions))
	errs := make([]error, len(positions))
	sem := make(chan struct{}, tsWindowWorkers)
	var wg sync.WaitGroup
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

			attemptWindows := []int64{window}
			if window*2 <= tsWindowMax*2 {
				attemptWindows = append(attemptWindows, min64(window*2, fileSize))
			}
			var lastErr error
			for _, size := range attemptWindows {
				start, length := tsWindowRange(fileSize, duration, pos, size, packet)
				if length < 65536 {
					lastErr = fmt.Errorf("窗口太小")
					continue
				}
				data, ferr := readWindow(ctx, r, start, length)
				if ferr != nil {
					lastErr = ferr
					continue
				}
				path := filepath.Join(tmpdir, fmt.Sprintf("w%03d.ts", i))
				if werr := os.WriteFile(path, data, 0o600); werr != nil {
					lastErr = werr
					continue
				}
				jpeg, derr := decodeTSWindow(ctx, cfg, path, cellWidth)
				os.Remove(path)
				if derr == nil {
					frames[i] = jpeg
					return
				}
				lastErr = derr
			}
			errs[i] = fmt.Errorf("第 %d/%d 个 TS 窗口失败：%v", i+1, len(positions), lastErr)
		}(i, pos)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return frames, nil
}

// readWindow 读取一个数据窗口（带重试）。
func readWindow(ctx context.Context, r reader, start, length int64) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= tsWindowAttempts; attempt++ {
		data, err := r.read(ctx, start, length)
		if err == nil && int64(len(data)) == length {
			return data, nil
		}
		if err == nil {
			err = fmt.Errorf("只读到 %d/%d 字节", len(data), length)
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

// decodeTSWindow 本地解出窗口里的第一个关键帧。
func decodeTSWindow(ctx context.Context, cfg Config, path string, width int) ([]byte, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, err
	}
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,format=yuvj420p", width, width)
	stdout, stderr, err := runFFmpeg(ctx, cfg, secondsTimeout(tsDecodeTimeout), ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-skip_frame", "nokey",
		"-f", "mpegts", "-i", path,
		"-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", vf, "-q:v", "3", "-f", "mjpeg", "pipe:1")
	if err != nil {
		return nil, videoError("noframe", "TS 窗口本地抽帧失败："+lastLine(string(stderr)), err)
	}
	if len(stdout) < tsMinJPEGBytes || stdout[0] != 0xFF || stdout[1] != 0xD8 {
		return nil, videoError("noframe", "TS 窗口没有返回有效 JPEG", nil)
	}
	return append([]byte(nil), stdout...), nil
}
