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

// FailureRecord 一条失败记录。路径用 OpenList 虚拟路径，便于刷新后仍然有效。
type FailureRecord struct {
	Path      string    `json:"path"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

// FailureStore 是 failed_videos.json 的封装，记录失败视频以便下次跳过。
// 所有方法都持锁，后台只有一个刮削任务在使用它。
type FailureStore struct {
	mu   sync.Mutex
	path string
	data map[string]FailureRecord
}

var (
	failureStoreOnce sync.Once
	failureStore     *FailureStore
)

// Failures 返回全局失败记录（放在数据目录下）。
func Failures() *FailureStore {
	failureStoreOnce.Do(func() {
		failureStore = &FailureStore{
			path: filepath.Join(conf.DataDir, "video_scan_failed.json"),
			data: map[string]FailureRecord{},
		}
		failureStore.load()
	})
	return failureStore
}

func (s *FailureStore) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var list []FailureRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		log.Warnf("[videoscan] 读取失败清单失败，已忽略：%v", err)
		return
	}
	for _, r := range list {
		if r.Path != "" {
			s.data[r.Path] = r
		}
	}
}

func (s *FailureStore) save() {
	list := make([]FailureRecord, 0, len(s.data))
	for _, r := range s.data {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Timestamp.Before(list[j].Timestamp) })
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		log.Warnf("[videoscan] 创建失败清单目录失败：%v", err)
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Warnf("[videoscan] 写入失败清单失败：%v", err)
		return
	}
	_ = os.Rename(tmp, s.path)
}

// Has 判断某个虚拟路径是否记录在失败清单里。
func (s *FailureStore) Has(virtualPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.data[virtualPath]
	return ok
}

// Add 记录一次失败（同路径覆盖）。
func (s *FailureStore) Add(virtualPath, reason, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[virtualPath] = FailureRecord{
		Path:      virtualPath,
		Reason:    reason,
		Message:   message,
		Timestamp: time.Now(),
	}
	s.save()
}

// Remove 处理成功后从失败清单移除。
func (s *FailureStore) Remove(virtualPath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[virtualPath]; !ok {
		return
	}
	delete(s.data, virtualPath)
	s.save()
}

// Count 失败清单条数。
func (s *FailureStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data)
}

// Clear 清空失败清单。
func (s *FailureStore) Clear() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.data)
	s.data = map[string]FailureRecord{}
	s.save()
	return n
}

// Entries 返回失败清单快照。
func (s *FailureStore) Entries() []FailureRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]FailureRecord, 0, len(s.data))
	for _, r := range s.data {
		out = append(out, r)
	}
	// map 遍历顺序随机，固定按时间倒序，前端每次刷新顺序才稳定。
	sort.Slice(out, func(i, j int) bool { return out[i].Timestamp.After(out[j].Timestamp) })
	return out
}

// tempRoot 返回程序临时目录（不存在时退回系统临时目录）。
func tempRoot() string {
	dir := conf.Conf.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	return dir
}

// secondsTimeout 把秒数转换成 time.Duration。
func secondsTimeout(seconds float64) time.Duration {
	return time.Duration(seconds * float64(time.Second))
}
