package videothumb

import (
	"os"
	"path/filepath"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

// Capture 是复制过程中顺带写下的本地视频副本。
type Capture struct {
	file      *os.File
	path      string
	videoName string
	size      int64
}

// ShouldCapture 判断一个复制任务是否需要保留本地副本用于抽帧。
func ShouldCapture(videoName string, size int64) bool {
	if !LoadConfig().Enabled || !IsVideo(videoName) || size < 0 {
		return false
	}
	if size > maxLocalBytes {
		log.Infof("[videothumb] %s：文件超过 %.0f GB，只复制不生成缩略图",
			videoName, float64(maxLocalBytes)/1024/1024/1024)
		return false
	}
	return true
}

// NewCapture 创建保留原扩展名的本地临时文件。
func NewCapture(videoName string) (*Capture, error) {
	dir := conf.Conf.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, temporaryPattern+filepath.Ext(videoName))
	if err != nil {
		return nil, err
	}
	return &Capture{file: f, path: f.Name(), videoName: videoName}, nil
}

func (c *Capture) Write(p []byte) (int, error) {
	n, err := c.file.Write(p)
	c.size += int64(n)
	return n, err
}

// CloseWriter 关闭文件，后续可重新打开。
func (c *Capture) CloseWriter() error { return c.file.Close() }

// Path 临时文件路径。
func (c *Capture) Path() string { return c.path }

// Size 已写入的字节数。
func (c *Capture) Size() int64 { return c.size }

// Open 重新打开临时文件用于上传。
func (c *Capture) Open() (*os.File, error) { return os.Open(c.path) }

// Remove 删除临时文件。
func (c *Capture) Remove() {
	if c == nil {
		return
	}
	_ = c.file.Close()
	_ = os.Remove(c.path)
}
