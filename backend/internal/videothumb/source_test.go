package videothumb

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
)

// 找到可用的 ffmpeg/ffprobe，找不到时跳过。
func findTools(t *testing.T) (string, string) {
	t.Helper()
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
	return ffmpeg, ffprobe
}

// 生成一个测试视频，返回路径。
func makeTestVideo(t *testing.T, ffmpeg string, seconds int) string {
	t.Helper()
	dir := t.TempDir()
	video := filepath.Join(dir, "test.mp4")
	cmd := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration="+strconv.Itoa(seconds)+":size=320x240:rate=10",
		"-pix_fmt", "yuv420p", video)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("生成测试视频失败: %v %s", err, out)
	}
	return video
}

// 用一个支持 Range 的本地 HTTP 服务暴露测试视频，模拟远程存储。
func makeRangeServer(t *testing.T, path string) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ranges, _ := http_range.ParseRange(req.Header.Get("Range"), int64(len(data)))
		if len(ranges) == 0 {
			w.Header().Set("Accept-Ranges", "bytes")
			_, _ = w.Write(data)
			return
		}
		r := ranges[0]
		end := r.Start + r.Length
		if end > int64(len(data)) {
			end = int64(len(data))
		}
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(r.Start, 10)+"-"+
			strconv.FormatInt(end-1, 10)+"/"+strconv.Itoa(len(data)))
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[r.Start:end])
	}))
}

// 验证本地流式代理能正确响应 ffmpeg 的 Range 请求。
func TestLocalRangeProxy(t *testing.T) {
	ffmpeg, ffprobe := findTools(t)
	conf.Conf = &conf.Config{TempDir: t.TempDir()}
	video := makeTestVideo(t, ffmpeg, 5)
	srv := makeRangeServer(t, video)
	defer srv.Close()

	// 构造一个只依赖 HTTP 的 RangeReader，直接测试 LocalRange 的 serveRange。
	rr := stream.RangeReaderFunc(func(ctx context.Context, r http_range.Range) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Range", "bytes="+strconv.FormatInt(r.Start, 10)+"-"+strconv.FormatInt(r.Start+r.Length-1, 10))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		return resp.Body, nil
	})
	local := &LocalRange{size: fileSize(t, video), rr: rr}
	addr, err := ensureProxyServer()
	if err != nil {
		t.Fatalf("启动本地代理失败: %v", err)
	}
	proxyMu.Lock()
	proxySources["test"] = local
	proxyMu.Unlock()
	t.Cleanup(func() {
		proxyMu.Lock()
		delete(proxySources, "test")
		proxyMu.Unlock()
	})
	url := "http://" + addr + proxyPathPrefix + "test/test.mp4"

	// 用 ffprobe 通过本地代理读取时长。
	cfg := Config{Enabled: true, Width: 320, DecodeWorkers: 2, FFmpegWorkers: 2, FFmpeg: ffmpeg, FFprobe: ffprobe}
	src := FrameSource{Input: url}
	d, err := ProbeSourceDuration(context.Background(), cfg, src)
	if err != nil || d < 4 || d > 6 {
		t.Fatalf("通过本地代理读取时长 = %v, %v", d, err)
	}
	frame, err := ExtractSourceFrame(context.Background(), cfg, src, 2.0, 320)
	if err != nil || len(frame) < 1000 {
		t.Fatalf("通过本地代理抽帧 = %d bytes, %v", len(frame), err)
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}
