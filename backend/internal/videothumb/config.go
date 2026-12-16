// Package videothumb 在 OpenList 复制视频时顺带生成 Purer 兼容的缩略图和雪碧图。
package videothumb

import (
	"fmt"
	stdpath "path"
	"regexp"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
)

const (
	thumbnailWidth    = 320
	spriteCols        = 5
	spriteStart       = 0.10
	spriteEnd         = 0.95
	maxSpriteBytes    = 1024 * 1024
	minThumbnailBytes = 1500
	// 复制时保留本地临时副本的大小上限，超过只复制不抽帧。
	maxLocalBytes = int64(16) << 30

	frameTimeoutSec   = 120
	composeTimeoutSec = 180
	retryShifts       = "0,-0.25,-0.6,-1.2,-2.5,-5"
	temporaryPattern  = "openlist-vthumb-*"
	// 文件名前缀（不含 *）：os.CreateTemp 会自己追加随机后缀，
	// 不能在 pattern 里再写一个 *，否则 Windows 上会得到非法文件名。
	temporaryPrefix = "openlist-vthumb-"
)

// DefaultUnsupportedCodecs 是默认跳过的编码（大写 fourcc）。
// AVI 头里识别到就直接跳过，不计失败。
var DefaultUnsupportedCodecs = []string{"CUVC"}

var (
	durationPrefixRe = regexp.MustCompile(`^(\d{2})\.(\d{2})\.(\d{2})_`)
	spriteTagRe      = regexp.MustCompile(`~(\d{1,2})x(\d{1,2})$`)
)

var videoExts = map[string]bool{
	".mp4": true, ".m4v": true, ".mkv": true, ".webm": true, ".mov": true,
	".avi": true, ".wmv": true, ".flv": true, ".ts": true, ".m2ts": true,
	".mpg": true, ".mpeg": true, ".3gp": true, ".3g2": true, ".ogv": true,
	// 与文件夹刮削脚本保持一致，补上常见但少见的容器/编码扩展名。
	".m4s": true, ".f4v": true, ".mk3d": true, ".qt": true, ".divx": true,
	".xvid": true, ".asf": true, ".wm": true, ".wtv": true, ".dvr-ms": true,
	".mts": true, ".m2t": true, ".mpe": true, ".m1v": true, ".m2v": true,
	".mpv": true, ".m2p": true, ".mpg2": true, ".vob": true, ".vro": true,
	".3gpp": true, ".3gp2": true, ".ogm": true, ".rm": true, ".rmvb": true,
	".dv": true, ".mxf": true, ".nut": true, ".amv": true, ".h264": true,
	".264": true, ".avc": true, ".h265": true, ".265": true, ".hevc": true,
	".ivf": true, ".y4m": true, ".bik": true, ".bk2": true, ".smk": true,
	".fli": true, ".flc": true, ".roq": true, ".gxf": true, ".m3u8": true,
}

// Config 是后台「视频缩略图」设置的一次快照。
type Config struct {
	Enabled       bool
	CacheRoot     string
	Width         int
	DecodeWorkers int
	ImageWorkers  int
	FFmpegWorkers int
	Rate115       float64
	Retries       int
	// PendingRetries 是复制后补生成缩略图的自动重试次数上限（0 表示不限，默认 3）。
	PendingRetries int
	FFmpeg         string
	FFprobe        string

	// ---- 文件夹刮削（videoscan） ----
	ScanReadMode     string  // proxy / remote / temp
	ScanRate         float64 // 扫描阶段每秒最多列目录次数，0 表示不限
	ScanMinVideoSecs float64 // 每个视频的最低处理时间（秒）
	ScanRetryFailed  bool    // 是否重试失败清单里的视频
	ScanThrottleMins float64 // 被限流后暂停多少分钟再继续；0 表示暂停到手动继续
}

// LoadConfig 读取后台设置，非法值回落到脚本默认值。
func LoadConfig() Config {
	return Config{
		Enabled:   setting.GetBool(conf.VideoThumbEnabled),
		CacheRoot: setting.GetStr(conf.VideoThumbCacheRoot, "/UC/cache"),
		// 单格宽度固定 320px，不再提供设置项。
		Width:         thumbnailWidth,
		DecodeWorkers: clampInt(setting.GetInt(conf.VideoThumbDecodeWorkers, 1), 1, 16),
		ImageWorkers:  clampInt(setting.GetInt(conf.VideoThumbImageWorkers, 1), 1, 16),
		FFmpegWorkers: clampInt(setting.GetInt(conf.VideoThumbFFmpegWorkers, 4), 1, 32),
		Rate115:       clampFloat(setting.GetFloat(conf.VideoThumbRate115, 2), 0, 100),
		Retries:       clampInt(setting.GetInt(conf.VideoThumbRetries, 3), 1, 10),
		// 补生成重试次数：0 表示不限，最多允许到 20。
		PendingRetries: clampInt(setting.GetInt(conf.VideoThumbPendingRetries, 3), 0, 20),
		FFmpeg:         strings.TrimSpace(setting.GetStr(conf.VideoThumbFFmpegPath)),
		FFprobe:        strings.TrimSpace(setting.GetStr(conf.VideoThumbFFprobePath)),

		ScanReadMode:     normalizeReadMode(setting.GetStr(conf.VideoScanReadMode, ReadModeProxy)),
		ScanRate:         clampFloat(setting.GetFloat(conf.VideoScanScanRate, 2), 0, 100),
		ScanMinVideoSecs: clampFloat(setting.GetFloat(conf.VideoScanMinVideoSecond, 4), 0, 600),
		ScanRetryFailed:  setting.GetBool(conf.VideoScanRetryFailed),
		ScanThrottleMins: clampFloat(setting.GetFloat(conf.VideoScanThrottleMinutes, 30), 0, 1440),
	}
}

func normalizeReadMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case ReadModeRemote:
		return ReadModeRemote
	case ReadModeTemp:
		return ReadModeTemp
	default:
		return ReadModeProxy
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo || v != v {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// IsVideo 按扩展名判断是否为视频。
func IsVideo(name string) bool {
	return videoExts[strings.ToLower(stdpath.Ext(name))]
}

// DurationFromName 读取文件名开头的 HH.MM.SS_ 前缀。
func DurationFromName(name string) float64 {
	m := durationPrefixRe.FindStringSubmatch(name)
	if m == nil {
		return 0
	}
	hours, _ := strconv.Atoi(m[1])
	minutes, _ := strconv.Atoi(m[2])
	seconds, _ := strconv.Atoi(m[3])
	if minutes >= 60 || seconds >= 60 {
		return 0
	}
	total := hours*3600 + minutes*60 + seconds
	if total <= 0 {
		return 0
	}
	return float64(total)
}

// DurationPrefix 把秒数格式化成 HH.MM.SS_（四舍五入，与 App 一致）。
func DurationPrefix(seconds float64) string {
	total := int(seconds + 0.5)
	if total < 0 {
		total = 0
	}
	return fmt.Sprintf("%02d.%02d.%02d_", total/3600, (total%3600)/60, total%60)
}

// CacheBaseName 返回缓存文件名主体。已带时长前缀时不再叠加。
func CacheBaseName(videoName string, duration float64) string {
	if durationPrefixRe.MatchString(videoName) {
		return videoName
	}
	if duration <= 0 {
		return videoName
	}
	return DurationPrefix(duration) + videoName
}

// ThumbnailName 普通缩略图文件名。
func ThumbnailName(videoName string, duration float64) string {
	return CacheBaseName(videoName, duration) + ".jpg"
}

// SpriteName 雪碧图文件名。
func SpriteName(videoName string, duration float64, rows int) string {
	return fmt.Sprintf("%s~%dx%d.jpg", CacheBaseName(videoName, duration), spriteCols, rows)
}

// FramePlan 按脚本规则决定雪碧图帧数：固定 5 列，行数随时长增加，
// 150 秒以上统一 5x5。因此调用方不需要再填写「雪碧图最短时长」。
func FramePlan(duration float64) (cols, rows, frames int) {
	switch {
	case duration < 30:
		frames = 5
	case duration < 60:
		frames = 10
	case duration < 90:
		frames = 15
	case duration < 120:
		frames = 20
	default:
		frames = 25
	}
	return spriteCols, frames / spriteCols, frames
}

// SpritePositions 在视频 10%–95% 区间内均匀取 count 个时间点（含两端）。
func SpritePositions(duration float64, count int) []float64 {
	if count <= 0 {
		return nil
	}
	start := duration * spriteStart
	end := duration * spriteEnd
	if count == 1 {
		return []float64{(start + end) / 2}
	}
	step := (end - start) / float64(count-1)
	positions := make([]float64, count)
	for i := range positions {
		positions[i] = start + step*float64(i)
	}
	return positions
}

// SplitSpriteSuffix 把 `00.10.00_vid.mp4~5x5` 拆成主体与格子。
func SplitSpriteSuffix(base string) (string, int, int, bool) {
	m := spriteTagRe.FindStringSubmatch(base)
	if m == nil {
		return base, 0, 0, false
	}
	cols, _ := strconv.Atoi(m[1])
	rows, _ := strconv.Atoi(m[2])
	return base[:len(base)-len(m[0])], cols, rows, true
}

// MirrorDir 计算缓存镜像目录：缓存根 + 目标目录的完整虚拟路径。
func MirrorDir(cacheRoot, dstDir string) (string, error) {
	root := strings.TrimSpace(cacheRoot)
	if root == "" {
		return "", fmt.Errorf("未配置视频缩略图缓存根")
	}
	rootPath := stdpath.Clean("/" + strings.ReplaceAll(root, "\\", "/"))
	if rootPath == "/" {
		return "", fmt.Errorf("视频缩略图缓存根不能是根目录")
	}
	dst := stdpath.Clean("/" + strings.TrimPrefix(strings.ReplaceAll(dstDir, "\\", "/"), "/"))
	if dst == rootPath || strings.HasPrefix(dst+"/", rootPath+"/") {
		return "", fmt.Errorf("目标目录位于缩略图缓存根内，已跳过")
	}
	return stdpath.Join(rootPath, strings.TrimPrefix(dst, "/")), nil
}
