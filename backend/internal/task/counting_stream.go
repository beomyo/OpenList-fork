package task

import "github.com/OpenListTeam/OpenList/v4/internal/model"

// CountingFileStreamer 包装一个 model.FileStreamer，统计实际从源读出的字节数。
//
// 驱动在 Put 里按自己的节奏读取文件流，进度回调的粒度各不相同（有的完全不回调），
// 所以传输速度统一以「源被读出的字节数」为准。读取发生在驱动的上传协程里，
// 计数经 onRead 更新速度计。
type CountingFileStreamer struct {
	model.FileStreamer
	total  int64
	done   int64
	onRead func(done, total int64)
}

// NewCountingFileStreamer 包装 streamer；total 为文件总大小（<=0 时取 streamer 的大小）。
// onRead 会在每次读到数据后调用，参数是累计已读字节与总字节。
func NewCountingFileStreamer(streamer model.FileStreamer, total int64, onRead func(done, total int64)) *CountingFileStreamer {
	if total <= 0 {
		total = streamer.GetSize()
	}
	return &CountingFileStreamer{
		FileStreamer: streamer,
		total:        total,
		onRead:       onRead,
	}
}

func (c *CountingFileStreamer) Read(p []byte) (int, error) {
	n, err := c.FileStreamer.Read(p)
	if n > 0 {
		c.done += int64(n)
		if c.onRead != nil {
			c.onRead(c.done, c.total)
		}
	}
	return n, err
}

// Close 关闭底层流；其余方法（RangeRead / CacheFullAndWriter / Closers）由内嵌字段提供。
func (c *CountingFileStreamer) Close() error {
	return c.FileStreamer.Close()
}
