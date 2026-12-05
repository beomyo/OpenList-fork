package videothumb

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ---------------------------------------------------------------------------
// AVI(DV) 快速路径
//
// 大 AVI（OpenDML）对远程 -ss 很不友好：ffmpeg 要读索引/扫 movi，经常卡死。
// DV 视频帧是定长的（NTSC 120000 / PAL 144000 字节），按「文件大小 × 时间占比」
// 估算位置，只读约 1MB 窗口，找到 00db 块后直接本地解码一帧。
// CUVC 等 ffmpeg 没有解码器的编码则快速失败，不再远程卡死。
// ---------------------------------------------------------------------------

const (
	aviHeadBytes     = 256 << 10
	aviWindowBytes   = 1 << 20
	aviWindowWorkers = 2
	aviDecodeTimeout = 60.0
	aviMinChunk      = 64 << 10
	aviMaxChunk      = 600 << 10
	aviMinJPEGBytes  = 800
)

var dvHandlers = map[string]bool{
	"dvsd": true, "dv25": true, "dv50": true, "dvh1": true, "dvhe": true,
	"dvc ": true, "dvcp": true, "dvpp": true,
}

// aviInfo 读 AVI 头得到的视频流信息。
type aviInfo struct {
	handler   string
	isDV      bool
	moviStart int64
	chunkIDs  []string
	width     int
	height    int
	duration  float64
}

type aviChunk struct {
	id      string
	payload int
	end     int
}

func iterAVIChunks(buf []byte, start, stop int) []aviChunk {
	var out []aviChunk
	pos := start
	limit := minInt(stop, len(buf))
	for pos+8 <= limit {
		id := string(buf[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(buf[pos+4:]))
		payload := pos + 8
		end := payload + size
		if end > len(buf) {
			return out
		}
		out = append(out, aviChunk{id: id, payload: payload, end: end})
		pos = end + size&1
	}
	return out
}

// aviVideoStream 返回 (handler, compression, width, height)；只找第一个 vids 流。
func aviVideoStream(buf []byte) (string, string, int, int, bool) {
	for _, list := range iterAVIChunks(buf, 12, len(buf)) {
		if list.id != "LIST" || list.payload+4 > len(buf) || string(buf[list.payload:list.payload+4]) != "hdrl" {
			continue
		}
		for _, strl := range iterAVIChunks(buf, list.payload+4, list.end) {
			if strl.id != "LIST" || strl.payload+4 > len(buf) || string(buf[strl.payload:strl.payload+4]) != "strl" {
				continue
			}
			handler, compression := "", ""
			width, height := 0, 0
			isVideo := false
			for _, item := range iterAVIChunks(buf, strl.payload+4, strl.end) {
				switch item.id {
				case "strh":
					if item.end-item.payload >= 8 {
						isVideo = string(buf[item.payload:item.payload+4]) == "vids"
						handler = string(buf[item.payload+4 : item.payload+8])
					}
				case "strf":
					if item.end-item.payload >= 20 {
						width = int(int32(binary.LittleEndian.Uint32(buf[item.payload+4:])))
						height = int(int32(binary.LittleEndian.Uint32(buf[item.payload+8:])))
						compression = string(buf[item.payload+16 : item.payload+20])
					}
				}
			}
			if isVideo {
				return handler, compression, width, height, true
			}
		}
	}
	return "", "", 0, 0, false
}

// aviMoviStart 找第一个 movi LIST 的起始偏移。
func aviMoviStart(buf []byte) int64 {
	pos := 12
	for pos+12 <= len(buf) {
		id := string(buf[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(buf[pos+4:]))
		if size < 8 {
			return -1
		}
		if id == "LIST" && string(buf[pos+8:pos+12]) == "movi" {
			return int64(pos + 12)
		}
		if pos+8+size > len(buf) {
			return -1
		}
		pos += 8 + size + size&1
	}
	return -1
}

// aviChunkID 判断视频数据块 ID：DV 帧通常放在 00db（未压缩），
// 但很多封装工具（含 ffmpeg）写的是 00dc（压缩）。先看 strh 的 handler，
// 再结合 indx 里记录的 dwChunkId。
func aviChunkID(buf []byte) string {
	for _, list := range iterAVIChunks(buf, 12, len(buf)) {
		if list.id != "LIST" || list.payload+4 > len(buf) || string(buf[list.payload:list.payload+4]) != "hdrl" {
			continue
		}
		for _, strl := range iterAVIChunks(buf, list.payload+4, list.end) {
			if strl.id != "LIST" || strl.payload+4 > len(buf) || string(buf[strl.payload:strl.payload+4]) != "strl" {
				continue
			}
			isVideo := false
			handler := ""
			candidate := ""
			for _, item := range iterAVIChunks(buf, strl.payload+4, strl.end) {
				switch item.id {
				case "strh":
					if item.end-item.payload >= 8 {
						isVideo = string(buf[item.payload:item.payload+4]) == "vids"
						handler = string(buf[item.payload+4 : item.payload+8])
					}
				case "indx":
					if item.end-item.payload >= 12 && isVideo {
						candidate = string(buf[item.payload+8 : item.payload+12])
					}
				}
			}
			if !isVideo {
				continue
			}
			if isNumericID(candidate) {
				return candidate
			}
			// DV 用 handler dvsd/dv25… 标识，帧在 00db；其他压缩流一般是 00dc。
			if dvHandlers[handler] {
				return "00db"
			}
			return "00dc"
		}
	}
	return "00db"
}

// aviChunkCandidates 返回要找的块 ID：优先 indx 记录的，其次按需补上 00db/00dc。
func aviChunkCandidates(buf []byte) []string {
	first := aviChunkID(buf)
	ids := []string{first}
	for _, other := range []string{"00db", "00dc"} {
		if other != first {
			ids = append(ids, other)
		}
	}
	return ids
}

func isNumericID(s string) bool {
	return len(s) >= 2 && s[0] >= '0' && s[0] <= '9' && s[1] >= '0' && s[1] <= '9'
}

// findVideoChunk 按候选 ID 依次查找最近的完整帧（DV 数据块大小在合理范围内）。
func findVideoChunk(window []byte, start, target int64, ids []string) ([]byte, bool) {
	for _, id := range ids {
		if _, frame, ok := findDVFrame(window, start, target, id); ok {
			return frame, true
		}
	}
	return nil, false
}

// parseAVIDuration 解析 avih/dmlh 的时长（秒）。
func parseAVIDuration(buf []byte) float64 {
	if len(buf) < 12 || string(buf[:4]) != "RIFF" || string(buf[8:12]) != "AVI " {
		return 0
	}
	u32 := func(offset int) uint64 {
		if offset+4 > len(buf) {
			return 0
		}
		return uint64(binary.LittleEndian.Uint32(buf[offset:]))
	}
	var micro, frames uint64
	if idx := indexBytes(buf, []byte("avih")); idx >= 0 && idx+28 <= len(buf) {
		start := idx + 8
		micro = u32(start)
		frames = u32(start + 16)
	}
	var dmlhFrames uint64
	if idx := indexBytes(buf, []byte("dmlh")); idx >= 0 && idx+12 <= len(buf) {
		dmlhFrames = u32(idx + 8)
	}
	total := maxU64(frames, dmlhFrames)
	if micro == 0 || total == 0 {
		return 0
	}
	duration := float64(micro) * float64(total) / 1_000_000.0
	if duration <= 0 || duration >= 24*3600 {
		return 0
	}
	return duration
}

// probeAVIDuration 只读文件头解析 AVI 时长（avih/dmlh），避免顺序扫描大文件。
func probeAVIDuration(ctx context.Context, r reader, fileSize int64) (float64, error) {
	if fileSize <= 0 {
		return 0, fastPathUnavailable("没有文件大小")
	}
	head, err := r.read(ctx, 0, min64(aviHeadBytes, fileSize))
	if err != nil {
		return 0, err
	}
	if len(head) < 12 || string(head[:4]) != "RIFF" || string(head[8:12]) != "AVI " {
		return 0, fastPathUnavailable("不是 AVI")
	}
	// openDML 大文件的真实帧数可能只记在 dmlh 里，而 dmlh 也可能在文件尾部；
	// 先看头部，读不到就补读尾部 64KB。
	if d := parseAVIDuration(head); d > 0 {
		return d, nil
	}
	tail := min64(64<<10, fileSize)
	extra, err := r.read(ctx, fileSize-tail, tail)
	if err != nil {
		return 0, err
	}
	if d := parseAVIDuration(append(head, extra...)); d > 0 {
		return d, nil
	}
	return 0, fastPathUnavailable("AVI 头部没有时长信息")
}

// prepareAVIInfo 读 AVI 头判断编码；不是 AVI 或不是 DV 时返回 fastPathUnavailable。
func prepareAVIInfo(ctx context.Context, r reader, fileSize int64, unsupported map[string]bool) (*aviInfo, error) {
	if fileSize <= 0 {
		return nil, fastPathUnavailable("没有文件大小")
	}
	head, err := r.read(ctx, 0, min64(aviHeadBytes, fileSize))
	if err != nil {
		return nil, err
	}
	if len(head) < 12 || string(head[:4]) != "RIFF" || string(head[8:12]) != "AVI " {
		return nil, fastPathUnavailable("不是 AVI")
	}
	handler, compression, width, height, ok := aviVideoStream(head)
	if !ok {
		return nil, fastPathUnavailable("没有视频轨")
	}
	codec := trimUpper(handler)
	if codec == "" {
		codec = trimUpper(compression)
	}
	if unsupported[codec] {
		return nil, videoError("noframe", "AVI 编码 "+codec+" 不受 ffmpeg 支持", nil)
	}
	if !dvHandlers[handler] && !dvHandlers[compression] {
		return nil, fastPathUnavailable("AVI 编码 %s 不在 DV 快速路径内", codec)
	}
	movi := aviMoviStart(head)
	if movi <= 0 {
		return nil, fastPathUnavailable("找不到 movi 数据区")
	}
	name := handler
	if name == "" {
		name = compression
	}
	return &aviInfo{
		handler:   name,
		isDV:      true,
		moviStart: movi,
		chunkIDs:  aviChunkCandidates(head),
		width:     width,
		height:    height,
		duration:  parseAVIDuration(head),
	}, nil
}

// findDVFrame 在窗口里找离目标最近的完整 DV 帧。
func findDVFrame(window []byte, start, target int64, chunkID string) (int64, []byte, bool) {
	id := []byte(chunkID)
	bestDistance := int64(-1)
	var bestOffset int64
	var bestFrame []byte
	pos := 0
	for {
		idx := indexBytes(window[pos:], id)
		if idx < 0 {
			break
		}
		pos += idx
		if pos+8 <= len(window) {
			size := int(binary.LittleEndian.Uint32(window[pos+4:]))
			if size >= aviMinChunk && size <= aviMaxChunk && pos+8+size <= len(window) {
				absolute := start + int64(pos)
				distance := absolute - target
				if distance < 0 {
					distance = -distance
				}
				if bestDistance < 0 || distance < bestDistance {
					bestDistance = distance
					bestOffset = absolute
					bestFrame = window[pos+8 : pos+8+size]
				}
			}
		}
		pos += 4
	}
	if bestDistance < 0 {
		return 0, nil, false
	}
	return bestOffset, bestFrame, true
}

// extractDVFrames 按字节窗口从 DV AVI 取回全部帧。
func extractDVFrames(ctx context.Context, cfg Config, r reader, fileSize int64, duration float64, positions []float64, info *aviInfo, cellWidth int) ([][]byte, error) {
	if duration <= 0 {
		return nil, fastPathUnavailable("时长为零")
	}
	span := fileSize - info.moviStart
	if span < 1 {
		span = 1
	}
	tmpdir, err := os.MkdirTemp(tempRoot(), temporaryPrefix+"dv-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpdir)

	windows := []int64{aviWindowBytes, aviWindowBytes * 2}
	frames := make([][]byte, len(positions))
	errs := make([]error, len(positions))
	sem := make(chan struct{}, aviWindowWorkers)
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
			target := info.moviStart + int64(float64(span)*pos/duration)
			var lastErr error
			for _, size := range windows {
				start := target - size/2
				if start < info.moviStart {
					start = info.moviStart
				}
				start -= start % 2
				if start+size > fileSize {
					start = fileSize - size
					if start < info.moviStart {
						start = info.moviStart
					}
				}
				length := size
				if start+length > fileSize {
					length = fileSize - start
				}
				if length < 65536 {
					lastErr = fmt.Errorf("窗口太小")
					continue
				}
				data, rerr := readWindow(ctx, r, start, length)
				if rerr != nil {
					lastErr = rerr
					continue
				}
				frame, found := findVideoChunk(data, start, target, info.chunkIDs)
				if !found {
					lastErr = fmt.Errorf("窗口里没有完整的 DV 帧")
					continue
				}
				path := filepath.Join(tmpdir, fmt.Sprintf("f%03d.dv", i))
				if werr := os.WriteFile(path, frame, 0o600); werr != nil {
					lastErr = werr
					continue
				}
				jpeg, derr := decodeDVFrame(ctx, cfg, path, cellWidth)
				os.Remove(path)
				if derr == nil {
					frames[i] = jpeg
					return
				}
				lastErr = derr
			}
			errs[i] = fmt.Errorf("第 %d/%d 个 DV 窗口失败：%v", i+1, len(positions), lastErr)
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

func decodeDVFrame(ctx context.Context, cfg Config, path string, width int) ([]byte, error) {
	ffmpeg, err := resolveFFmpeg(cfg)
	if err != nil {
		return nil, err
	}
	vf := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,format=yuvj420p", width, width)
	stdout, stderr, err := runFFmpeg(ctx, cfg, secondsTimeout(aviDecodeTimeout), ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "dv", "-i", path,
		"-map", "0:v:0", "-frames:v", "1", "-an", "-sn",
		"-vf", vf, "-q:v", "3", "-f", "mjpeg", "pipe:1")
	if err != nil {
		return nil, videoError("noframe", "DV 本地解码失败："+lastLine(string(stderr)), err)
	}
	if len(stdout) < aviMinJPEGBytes || stdout[0] != 0xFF || stdout[1] != 0xD8 {
		return nil, videoError("noframe", "DV 解码没有返回有效 JPEG", nil)
	}
	return append([]byte(nil), stdout...), nil
}

func indexBytes(buf, sep []byte) int {
	for i := 0; i+len(sep) <= len(buf); i++ {
		match := true
		for j := range sep {
			if buf[i+j] != sep[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func maxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func trimUpper(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c > ' ' {
			if c >= 'a' && c <= 'z' {
				c -= 32
			}
			out = append(out, c)
		}
	}
	return string(out)
}
