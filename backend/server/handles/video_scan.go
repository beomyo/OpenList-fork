package handles

import (
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/videothumb"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

// StartVideoScanReq 启动文件夹刮削。
type StartVideoScanReq struct {
	Path          string `json:"path"`
	CacheRoot     string `json:"cache_root"`
	ReadMode      string `json:"read_mode"`
	Workers       int    `json:"workers"`
	DecodeWorkers int    `json:"decode_workers"`
	// Rate 不传时按「每个视频最低处理时间」换算；显式传 0 表示不限速。
	Rate        *float64 `json:"rate"`
	RetryFailed bool     `json:"retry_failed"`
	Compress    *bool    `json:"compress"`
	// ThrottleRetryMinutes >0 限流后等 N 分钟自动重试；=0 直接暂停等手动继续；不传则用后台设置
	ThrottleRetryMinutes *float64 `json:"throttle_retry_minutes"`
}

// scanRateOrDefault 把未指定的任务速率换算成默认值。
// 传了值就原样使用（0 表示不限速，不再被设置覆盖）；没传才换算。
func scanRateOrDefault(rate *float64) float64 {
	if rate != nil {
		return *rate
	}
	minSecs := setting.GetFloat(conf.VideoScanMinVideoSecond, 4)
	if minSecs <= 0 {
		return 0
	}
	return 1 / minSecs
}

// StartVideoScan 启动一个后台文件夹刮削任务。
// POST /admin/video_scan/start
func StartVideoScan(c *gin.Context) {
	var req StartVideoScanReq
	if err := c.ShouldBind(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		common.ErrorStrResp(c, "请选择要刮削的文件夹", 400)
		return
	}
	opts := videothumb.ScanOptions{
		Root:          path,
		CacheRoot:     strings.TrimSpace(req.CacheRoot),
		ReadMode:      req.ReadMode,
		Workers:       req.Workers,
		DecodeWorkers: req.DecodeWorkers,
		// 前端不传速率时按「每个视频最低处理时间」换算，保持两处参数一致；
		// 传了 0 则明确表示不限速。
		Rate:        scanRateOrDefault(req.Rate),
		RetryFailed: req.RetryFailed,
		Compress:    req.Compress == nil || *req.Compress,
		ThrottleRetryMinutes: func() float64 {
			if req.ThrottleRetryMinutes == nil {
				return -1
			}
			return *req.ThrottleRetryMinutes
		}(),
	}
	state, err := videothumb.StartScan(opts)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	common.SuccessResp(c, state)
}

// StopVideoScan 停止当前刮削任务。
// POST /admin/video_scan/stop
func StopVideoScan(c *gin.Context) {
	if !videothumb.StopScan() {
		common.ErrorStrResp(c, "没有正在运行的刮削任务", 400)
		return
	}
	common.SuccessResp(c)
}

// ResumeVideoScan 继续被限流暂停的任务。
// POST /admin/video_scan/resume
func ResumeVideoScan(c *gin.Context) {
	if !videothumb.ResumeScan() {
		common.ErrorStrResp(c, "任务未处于暂停状态", 400)
		return
	}
	common.SuccessResp(c)
}

// GetVideoScanState 读取当前任务状态。
// GET /admin/video_scan/state
func GetVideoScanState(c *gin.Context) {
	state := videothumb.CurrentState()
	if state == nil {
		common.SuccessResp(c, gin.H{"running": false})
		return
	}
	common.SuccessResp(c, state)
}

// GetVideoScanFailures 读取失败清单。
// GET /admin/video_scan/failures
func GetVideoScanFailures(c *gin.Context) {
	entries := videothumb.Failures().Entries()
	common.SuccessResp(c, gin.H{"content": entries, "total": len(entries)})
}

// ClearVideoScanFailures 清空失败清单。
// POST /admin/video_scan/failures/clear
func ClearVideoScanFailures(c *gin.Context) {
	n := videothumb.Failures().Clear()
	common.SuccessResp(c, gin.H{"cleared": n})
}
