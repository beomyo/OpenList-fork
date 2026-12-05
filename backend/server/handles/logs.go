package handles

import (
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/logbuf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

// GetRecentLogs 返回内存中最近的服务端日志（不读磁盘）。
// GET /admin/logs/recent?limit=200&level=warn
func GetRecentLogs(c *gin.Context) {
	enabled := func() bool {
		v := setting.GetStr(conf.LogEnabled, "true")
		return v == "true" || v == "1"
	}

	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "200"))
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	minLevel := strings.ToLower(strings.TrimSpace(c.Query("level")))

	entries := logbuf.Recent(limit)
	if minLevel != "" && minLevel != "trace" {
		filtered := entries[:0]
		for _, e := range entries {
			if levelAtLeast(e.Level, minLevel) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}
	common.SuccessResp(c, gin.H{
		"enabled": enabled(),
		"content": entries,
		"total":   len(entries),
	})
}

// levelOrder 按 logrus 的级别顺序排列，用于 >= 过滤。
var levelOrder = map[string]int{
	"trace": 0, "debug": 1, "info": 2, "warning": 3, "warn": 3,
	"error": 4, "fatal": 5, "panic": 6,
}

func levelAtLeast(level, min string) bool {
	l, ok := levelOrder[strings.ToLower(level)]
	if !ok {
		l = 2
	}
	m, ok := levelOrder[min]
	if !ok {
		return true
	}
	return l >= m
}
