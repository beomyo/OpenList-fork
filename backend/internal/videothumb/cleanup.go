package videothumb

import (
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	log "github.com/sirupsen/logrus"
)

// 上一版实现留下、现在不再使用的设置项。新实现只保留 Config 里读取的 key。
// 注意：video_thumb_caesium_path 仍然有效（compress.go 会读取），不能放进这里，
// 否则每次启动都会把用户填写的路径删掉。
var obsoleteSettingKeys = []string{
	"video_thumb_same_storage",
	"video_thumb_percent",
	"video_thumb_sprite_enabled",
	"video_thumb_sprite_grid",
	"video_thumb_sprite_width",
	"video_thumb_sprite_min_duration",
	"video_thumb_workers",
	"video_thumb_max_file_size_gb",
	"video_thumb_compress_quality",
	"video_thumb_scan_rate",
	"video_thumb_width",
	"video_thumb_defaults_v2",
}

// CleanupObsoleteSettings 删除旧版本遗留、当前不再使用的设置项。
func CleanupObsoleteSettings() {
	for _, key := range obsoleteSettingKeys {
		item, err := op.GetSettingItemByKey(key)
		if err != nil || item == nil {
			continue
		}
		if err := op.DeleteSettingItemByKey(key); err != nil {
			log.Debugf("[videothumb] 清理旧设置 %s 跳过: %v", key, err)
		}
	}
}
