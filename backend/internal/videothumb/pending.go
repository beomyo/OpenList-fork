package videothumb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

// PendingRecord 是一条「复制时没能生成缩略图」的视频记录。
//
// 复制流程只在缩略图队列有空位时才顺带生成；队列满、或复制后生成失败时，
// 视频照常复制完成，但会被记进这里，由后台自动补生成任务稍后补齐。
// 如果源或目标是本机存储，记录会带上 LocalPath，补生成时直接读本地文件，
// 不再从目标存储回读视频；没有 LocalPath 时才回退到目标虚拟路径。
type PendingRecord struct {
	// Path 是视频在目标处的 OpenList 虚拟路径（存储挂载点 + 实际路径）。
	Path string `json:"path"`
	Dir  string `json:"dir"` // 目标目录虚拟路径，决定缩略图镜像到哪个缓存目录
	// LocalPath 可选：本机存储中的源文件或目标文件绝对路径。
	// 有值时补生成直接读本地文件，不再通过目标存储回读视频。
	LocalPath string    `json:"local_path,omitempty"`
	KeepLocal bool      `json:"keep_local,omitempty"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"message,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// PendingStore 是 video_thumb_pending.json 的封装。
// 复制任务（多个 worker）与补生成任务会并发访问，所有方法都持锁。
type PendingStore struct {
	mu   sync.Mutex
	path string
	data map[string]PendingRecord
}

var (
	pendingStoreOnce sync.Once
	pendingStore     *PendingStore
)

// Pending 返回全局待补生成清单（放在数据目录下）。
func Pending() *PendingStore {
	pendingStoreOnce.Do(func() {
		pendingStore = &PendingStore{
			path: filepath.Join(conf.DataDir, "video_thumb_pending.json"),
			data: map[string]PendingRecord{},
		}
		pendingStore.load()
	})
	return pendingStore
}

func (s *PendingStore) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var list []PendingRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		log.Warnf("[videothumb] 读取待补生成清单失败，已忽略：%v", err)
		return
	}
	for _, r := range list {
		if r.Path != "" {
			s.data[r.Path] = r
		}
	}
}

func (s *PendingStore) saveLocked() {
	list := make([]PendingRecord, 0, len(s.data))
	for _, r := range s.data {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Timestamp.Before(list[j].Timestamp) })
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		log.Warnf("[videothumb] 创建待补生成清单目录失败：%v", err)
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Warnf("[videothumb] 写入待补生成清单失败：%v", err)
		return
	}
	if err := os.Rename(tmp, s.path); err != nil {
		log.Warnf("[videothumb] 保存待补生成清单失败：%v", err)
	}
}

// Add 记录（或更新）一条待补生成记录。
func (s *PendingStore) Add(path, dir string) {
	s.AddWithLocal(path, dir, "", false)
}

// AddWithLocal 记录一条带本地文件路径的待补生成记录。
// localPath 存在时，补生成任务直接读该文件，不再从目标存储下载视频。
func (s *PendingStore) AddWithLocal(path, dir, localPath string, keepLocal bool) {
	if path == "" {
		return
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.data[path]
	if rec.Path == "" {
		rec = PendingRecord{Path: path, Dir: dir}
	}
	if rec.Dir == "" {
		rec.Dir = dir
	}
	rec.LocalPath = localPath
	rec.KeepLocal = keepLocal
	rec.Attempts = 0
	rec.LastError = ""
	rec.Timestamp = now
	s.data[path] = rec
	s.saveLocked()
}

// Fail 记录一次补生成失败，尝试次数 +1。
func (s *PendingStore) Fail(path, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.data[path]
	if !ok {
		return
	}
	rec.Attempts++
	rec.LastError = message
	rec.Timestamp = time.Now()
	s.data[path] = rec
	s.saveLocked()
}

// Remove 移除一条记录（生成成功或不再需要时调用）。
func (s *PendingStore) Remove(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[path]; !ok {
		return false
	}
	delete(s.data, path)
	s.saveLocked()
	return true
}

// Has 判断某个视频是否在待补生成清单里。
func (s *PendingStore) Has(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.data[path]
	return ok
}

// Count 返回当前待补生成数量。
func (s *PendingStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data)
}

// List 返回按时间排序的快照。
func (s *PendingStore) List() []PendingRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]PendingRecord, 0, len(s.data))
	for _, r := range s.data {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Timestamp.Before(list[j].Timestamp) })
	return list
}

// ExceededAttempts 判断某条记录是否已超过重试上限。
func (r PendingRecord) ExceededAttempts(max int) bool {
	return max > 0 && r.Attempts >= max
}
