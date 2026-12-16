package videothumb

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	log "github.com/sirupsen/logrus"
)

// ---------------------------------------------------------------------------
// 上传前的 JPEG 压缩（caesiumclt）
//
// 缩略图和雪碧图由 ffmpeg 以较高画质编码，再交给 caesiumclt 压一遍，缓存文件
// 能更小。找不到工具时跳过；压缩失败、结果比原图大、结果不是 JPEG 时一律保留原图。
// ---------------------------------------------------------------------------

const (
	caesiumToolName = "caesiumclt"
	caesiumTimeout  = 60.0
	caesiumQuality  = 80
)

var (
	caesiumMu     sync.Mutex
	caesiumTool   string
	caesiumWarned = map[string]bool{}
	// findCaesiumFn 可替换，便于测试锁的获取顺序。
	findCaesiumFn = findCaesium

	// caesiumReady 为 false 表示已明确关闭压缩（任务参数或后台设置）。
	caesiumReady = true
)

// findCaesium 查找 caesiumclt：显式路径 → PATH → 程序目录 / tools/ 下。
func findCaesium(explicit string) string {
	if explicit != "" {
		if p, err := exec.LookPath(explicit); err == nil {
			return p
		}
		if st, err := os.Stat(explicit); err == nil && !st.IsDir() {
			return explicit
		}
		return ""
	}
	names := []string{caesiumToolName}
	if filepath.Separator == '\\' {
		names = []string{caesiumToolName + ".exe", caesiumToolName}
	}
	// 后台「视频缩略图」设置里可显式指定路径。
	if v := strings.TrimSpace(setting.GetStr(conf.VideoThumbCaesiumPath)); v != "" {
		if p, err := exec.LookPath(v); err == nil {
			return p
		}
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			return v
		}
	}
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if self, err := executablePath(); err == nil {
		base := filepath.Dir(self)
		for _, name := range names {
			for _, dir := range []string{
				base,
				filepath.Join(base, "tools"),
				filepath.Join(base, "tools", caesiumToolName),
			} {
				p := filepath.Join(dir, name)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					return p
				}
			}
		}
	}
	return ""
}

// executablePath 返回可执行文件的真实路径。
//
// 在 Linux 上 os.Executable() 返回的是 /proc/self/exe，要用 EvalSymlinks 解析，
// 否则 filepath.Dir 得到 /proc/self，导致程序目录下的工具永远找不到。
func executablePath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		return resolved, nil
	}
	return self, nil
}

// ConfigureCompression 设置本次任务是否压缩（缺省开启）。
func ConfigureCompression(enabled bool) {
	caesiumMu.Lock()
	caesiumReady = enabled
	caesiumMu.Unlock()
}

// caesiumPath 返回缓存的工具路径（只查找一次）。
// caesiumPath 返回工具路径。只缓存找到的结果：程序目录/设置可能在运行后才就绪，
// 找不到时下次再查一次，避免启动早期的一次失败让整个进程都不再压缩。
func caesiumPath() string {
	caesiumMu.Lock()
	if caesiumTool != "" {
		tool := caesiumTool
		caesiumMu.Unlock()
		return tool
	}
	tool := findCaesiumFn("")
	if tool != "" {
		caesiumTool = tool
	}
	caesiumMu.Unlock()
	if tool == "" {
		// 必须在释放 caesiumMu 之后调用：warnCaesiumOnce 自身会再锁一次。
		warnCaesiumOnce("未找到 " + caesiumToolName + "，上传前压缩已跳过")
	}
	return tool
}

func warnCaesiumOnce(message string) {
	caesiumMu.Lock()
	if caesiumWarned[message] {
		caesiumMu.Unlock()
		return
	}
	caesiumWarned[message] = true
	caesiumMu.Unlock()
	log.Warnf("[videothumb] %s", message)
}

// optimizeJPEG 把一张 JPEG 压缩一遍；不可用、失败或没有变小时原样返回。
func optimizeJPEG(ctx context.Context, data []byte) []byte {
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		return data
	}
	caesiumMu.Lock()
	ready := caesiumReady
	caesiumMu.Unlock()
	if !ready {
		return data
	}
	tool := caesiumPath()
	if tool == "" {
		return data
	}
	dir, err := os.MkdirTemp(tempRoot(), temporaryPrefix+"caesium-*")
	if err != nil {
		return data
	}
	defer os.RemoveAll(dir)
	source := filepath.Join(dir, "in.jpg")
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0o700); err != nil {
		return data
	}
	if err := os.WriteFile(source, data, 0o600); err != nil {
		return data
	}
	runCtx, cancel := context.WithTimeout(ctx, secondsTimeout(caesiumTimeout))
	defer cancel()
	cmd := exec.CommandContext(runCtx, tool, "-q", strconv.Itoa(caesiumQuality), "-o", outDir, source)
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		warnCaesiumOnce("caesiumclt 运行失败（" + lastLine(string(stderr.Bytes())) + "），保留原图")
		return data
	}
	compressed, err := os.ReadFile(filepath.Join(outDir, "in.jpg"))
	if err != nil {
		warnCaesiumOnce("读取 caesiumclt 结果失败，保留原图")
		return data
	}
	if len(compressed) < 2 || compressed[0] != 0xFF || compressed[1] != 0xD8 || len(compressed) >= len(data) {
		return data
	}
	return compressed
}
