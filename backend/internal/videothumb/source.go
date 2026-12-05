package videothumb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	log "github.com/sirupsen/logrus"
)

// 读取方式（对应 video_scan_read_mode 设置）。
const (
	ReadModeProxy  = "proxy"  // 本地流式代理：Range 读取，交给 ffmpeg 的本地 HTTP 地址
	ReadModeRemote = "remote" // 直链：把存储给出的 URL + Header 直接交给 ffmpeg
	ReadModeTemp   = "temp"   // 临时副本：完整下载到本地临时目录后抽帧
)

// 单次 Range 读取的尝试次数；115 等存储偶发的 403 属于瞬时错误。
const rangeAttempts = 3

// 全局上游并发上限：同一时间只发这么多路 Range 请求。
var upstreamSem = make(chan struct{}, 4)

// LocalRange 把 OpenList 的 RangeReader 包装成本地采集器，并限制上游并发。
// 它不下载整个文件，只按需读取 ffmpeg 请求的范围。
type LocalRange struct {
	size int64
	rr   model.RangeReaderIF
	link *model.Link
}

// scanLinkArgs 返回请求直链时用的参数。
//
// 115 这类存储会用调用方传来的 User-Agent 去换取下载链接：UA 为空时换到的
// 签名在 CDN 上会被判为 invalid signature（403）。浏览器播放走 /d 时带的是
// 浏览器的 UA，所以能成功；刮削是在服务端发起的，必须主动给一个正常的 UA。
func scanLinkArgs() model.LinkArgs {
	return model.LinkArgs{
		Header: http.Header{"User-Agent": []string{scanUserAgent}},
		Type:   "videoscan",
	}
}

const scanUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"

// NewLocalRange 通过 op.Link 打开一个虚拟路径，返回可随机读取的采集器。
// 优先使用 Link.RangeReader；没有时退回 Link.URL + Header 的 HTTP Range。
func NewLocalRange(ctx context.Context, virtualPath string, fallbackSize int64) (*LocalRange, error) {
	storage, actual, err := op.GetStorageAndActualPath(virtualPath)
	if err != nil {
		return nil, err
	}
	link, obj, err := op.Link(ctx, storage, actual, scanLinkArgs())
	if err != nil {
		return nil, err
	}
	size := obj.GetSize()
	if size <= 0 {
		size = fallbackSize
	}
	if link.ContentLength > 0 {
		size = link.ContentLength
	}
	rr, err := stream.GetRangeReaderFromLink(size, link)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	return &LocalRange{size: size, rr: rr, link: link}, nil
}

func (r *LocalRange) Size() int64 { return r.size }

func (r *LocalRange) Close() error {
	if r.link != nil {
		return r.link.Close()
	}
	return nil
}

// RangeRead 读取 [offset, offset+length) 区间；length<0 表示读到末尾。
// read 是 reader 接口的实现：把区间完整读进内存，供快速路径使用。
func (r *LocalRange) read(ctx context.Context, offset, length int64) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	rc, err := r.RangeRead(ctx, offset, length)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	buf := make([]byte, 0, length)
	chunk := make([]byte, 256<<10)
	var got int64
	for got < length {
		n, readErr := rc.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			got += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	if got != length {
		return nil, fmt.Errorf("只读到 %d/%d 字节", got, length)
	}
	return buf, nil
}

func (r *LocalRange) RangeRead(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
	if offset < 0 {
		offset = 0
	}
	if r.size > 0 && offset > r.size {
		return nil, io.EOF
	}
	want := length
	if want < 0 || (r.size > 0 && offset+want > r.size) {
		if r.size > 0 {
			want = r.size - offset
		} else {
			want = -1
		}
	}
	var lastErr error
	for attempt := 1; attempt <= rangeAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case upstreamSem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		rc, err := r.rr.RangeRead(ctx, http_range.Range{Start: offset, Length: want})
		<-upstreamSem
		if err == nil {
			return rc, nil
		}
		lastErr = err
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errs.IsObjectNotFound(err) {
			return nil, err
		}
		if attempt < rangeAttempts {
			t := time.NewTimer(time.Duration(attempt) * 500 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
	}
	return nil, lastErr
}

// serveRange 处理本地代理端点发来的 Range 请求。
func (r *LocalRange) serveRange(w http.ResponseWriter, req *http.Request) {
	size := r.size
	if size <= 0 {
		http.Error(w, "unknown size", http.StatusInternalServerError)
		return
	}
	start, length := int64(0), size
	ranged := false
	if rng := req.Header.Get("Range"); rng != "" {
		parsed, err := http_range.ParseRange(rng, size)
		if err != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			http.Error(w, err.Error(), http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if len(parsed) > 0 {
			start, length, ranged = parsed[0].Start, parsed[0].Length, true
		}
	}
	rc, err := r.RangeRead(req.Context(), start, length)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", utils.GetMimeType(path.Base(req.URL.Path)))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", length))
	if ranged {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	_, _ = io.Copy(w, rc)
}

// ============================================================================
// 方式一：本地流式代理（proxy）
// ============================================================================

const proxyPathPrefix = "/videoscan/"

var (
	proxyServerOnce sync.Once
	proxyServerAddr string
	proxyServerErr  error
	proxySources    = map[string]*LocalRange{}
	proxyMu         sync.Mutex
	proxyToken      uint64
)

// proxyServeHTTP 按路径里的令牌查找视频源。
// 不用 http.ServeMux 是因为它在 1.22+ 会对重复注册 panic，而刮削过程中
// 同一个地址会被反复打开/释放；这里用自建路由表最简单可靠。
func proxyServeHTTP(w http.ResponseWriter, req *http.Request) {
	rest := strings.TrimPrefix(req.URL.Path, proxyPathPrefix)
	id, _, _ := strings.Cut(rest, "/")
	proxyMu.Lock()
	local := proxySources[id]
	proxyMu.Unlock()
	if local == nil {
		http.NotFound(w, req)
		return
	}
	local.serveRange(w, req)
}

// ensureProxyServer 在回环地址上启动一个极小的 HTTP 服务，只给本机 ffmpeg 用。
func ensureProxyServer() (string, error) {
	proxyServerOnce.Do(func() {
		srv := &http.Server{
			Handler:           http.HandlerFunc(proxyServeHTTP),
			ReadHeaderTimeout: 10 * time.Second,
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			proxyServerErr = err
			return
		}
		proxyServerAddr = ln.Addr().String()
		go func() {
			if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				log.Warnf("[videoscan] 本地流式代理已停止: %v", serveErr)
			}
		}()
	})
	return proxyServerAddr, proxyServerErr
}

// InitVideoScan 在程序启动时就准备好本地流式代理，避免第一次刮削时
// 在 ffmpeg 首次请求前才建监听（失败时也更早暴露）。
func InitVideoScan() {
	if addr, err := ensureProxyServer(); err != nil {
		log.Warnf("[videoscan] 本地流式代理启动失败，将在任务中重试: %v", err)
	} else {
		log.Infof("[videoscan] 本地流式代理已就绪 @ %s", addr)
	}
}

// OpenProxyURL 通过本地流式代理暴露一个虚拟路径，返回可交给 ffmpeg 的地址。
// 调用方必须在处理完该视频后调用 release。
func OpenProxyURL(ctx context.Context, virtualPath string, size int64) (string, func(), error) {
	addr, err := ensureProxyServer()
	if err != nil {
		return "", nil, err
	}
	local, err := NewLocalRange(ctx, virtualPath, size)
	if err != nil {
		return "", nil, err
	}
	proxyMu.Lock()
	proxyToken++
	id := fmt.Sprintf("%d", proxyToken)
	proxySources[id] = local
	proxyMu.Unlock()

	released := false
	var releaseMu sync.Mutex
	release := func() {
		releaseMu.Lock()
		if released {
			releaseMu.Unlock()
			return
		}
		released = true
		releaseMu.Unlock()
		proxyMu.Lock()
		delete(proxySources, id)
		proxyMu.Unlock()
		_ = local.Close()
	}
	name := path.Base(virtualPath)
	return fmt.Sprintf("http://%s%s%s/%s", addr, proxyPathPrefix, id, url.PathEscape(name)), release, nil
}

// ============================================================================
// 方式二：直链（remote）
// ============================================================================

// OpenRemoteURL 返回存储给出的直链和请求头。只有能给出 http(s) 直链的存储支持。
func OpenRemoteURL(ctx context.Context, virtualPath string) (string, http.Header, func(), error) {
	storage, actual, err := op.GetStorageAndActualPath(virtualPath)
	if err != nil {
		return "", nil, nil, err
	}
	link, _, err := op.Link(ctx, storage, actual, scanLinkArgs())
	if err != nil {
		return "", nil, nil, err
	}
	u := link.URL
	if u == "" {
		_ = link.Close()
		return "", nil, nil, fmt.Errorf("该存储不提供直链，请改用 proxy 或 temp 方式")
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = conf.GetApiUrl(ctx) + u
	}
	header := link.Header.Clone()
	release := func() { _ = link.Close() }
	return u, header, release, nil
}

// ============================================================================
// 方式三：临时副本（temp）
// ============================================================================

// DownloadTemp 把虚拟路径完整下载到本地临时文件，返回本地路径和清理函数。
func DownloadTemp(ctx context.Context, virtualPath string, size int64, onProgress func(done, total int64)) (string, func(), error) {
	local, err := NewLocalRange(ctx, virtualPath, size)
	if err != nil {
		return "", nil, err
	}
	dir := conf.Conf.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		_ = local.Close()
		return "", nil, err
	}
	f, err := os.CreateTemp(dir, temporaryPrefix+path.Ext(virtualPath))
	if err != nil {
		_ = local.Close()
		return "", nil, err
	}
	localPath := f.Name()
	fail := func(e error) (string, func(), error) {
		_ = f.Close()
		_ = os.Remove(localPath)
		_ = local.Close()
		return "", nil, e
	}
	total := local.Size()
	rc, err := local.RangeRead(ctx, 0, -1)
	if err != nil {
		return fail(err)
	}
	defer rc.Close()
	buf := make([]byte, 1<<20)
	var done int64
	for {
		n, readErr := rc.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return fail(werr)
			}
			done += int64(n)
			if onProgress != nil {
				onProgress(done, total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fail(readErr)
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(localPath)
		_ = local.Close()
		return "", nil, err
	}
	return localPath, func() {
		_ = os.Remove(localPath)
		_ = local.Close()
	}, nil
}
