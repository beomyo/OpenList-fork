package videothumb

import "testing"

func TestShouldSkipWithPrefixedArtifacts(t *testing.T) {
	r := &scanRunner{}
	// 第一次扫完后缓存里的文件名带时长前缀，源文件名不带。
	entries := map[string]int64{
		"00.00.40_movie.mp4.jpg":     8606,
		"00.00.40_movie.mp4~5x2.jpg": 80337,
	}
	if !r.shouldSkip("/videos", "movie.mp4", 1<<20, entries) {
		t.Fatal("已生成缩略图+雪碧图的视频应跳过")
	}

	// 现在每个视频都有雪碧图（最短 5x1），只有缩略图说明产物不完整，必须处理。
	onlyThumb := map[string]int64{"00.00.05_clip.mp4.jpg": 1200}
	if r.shouldSkip("/videos", "clip.mp4", 1<<20, onlyThumb) {
		t.Fatal("只有缩略图、缺雪碧图时不应跳过")
	}

	// 短片（无时长前缀）缩略图+5x1 雪碧图齐全时跳过。
	shortDone := map[string]int64{
		"00.00.05_clip.mp4.jpg":     1200,
		"00.00.05_clip.mp4~5x1.jpg": 34000,
	}
	if !r.shouldSkip("/videos", "clip.mp4", 1<<20, shortDone) {
		t.Fatal("短片产物齐全时应跳过")
	}

	// 完全没有产物时必须处理。
	if r.shouldSkip("/videos", "new.mp4", 1<<20, map[string]int64{}) {
		t.Fatal("没有产物的视频不应跳过")
	}

	// 同名不同视频（前缀相同）不能被误判为已完成。
	other := map[string]int64{"00.00.40_movie2.mp4.jpg": 1200}
	if r.shouldSkip("/videos", "movie.mp4", 1<<20, other) {
		t.Fatal("不同文件名的产物不应算作当前视频已完成")
	}
}
