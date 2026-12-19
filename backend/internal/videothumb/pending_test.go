package videothumb

import (
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestPendingStoreLifecycle(t *testing.T) {
	old := conf.DataDir
	conf.DataDir = t.TempDir()
	t.Cleanup(func() { conf.DataDir = old })
	s := &PendingStore{
		path: conf.DataDir + "/video_thumb_pending.json",
		data: map[string]PendingRecord{},
	}
	s.Add("/dst/a.mp4", "/dst")
	if !s.Has("/dst/a.mp4") || s.Count() != 1 {
		t.Fatalf("add failed: count=%d", s.Count())
	}
	s.Add("/dst/a.mp4", "/dst") // 幂等，不重复计数
	if s.Count() != 1 {
		t.Fatalf("duplicate add changed count: %d", s.Count())
	}
	s.Fail("/dst/a.mp4", "boom")
	list := s.List()
	if len(list) != 1 || list[0].Attempts != 1 || list[0].LastError != "boom" {
		t.Fatalf("fail not recorded: %+v", list)
	}
	if !list[0].ExceededAttempts(1) || list[0].ExceededAttempts(3) {
		t.Fatalf("ExceededAttempts wrong: %+v", list[0])
	}
	if !s.Remove("/dst/a.mp4") || s.Count() != 0 {
		t.Fatalf("remove failed")
	}
	if s.Remove("/dst/a.mp4") {
		t.Fatalf("remove returned true for missing record")
	}
}

func TestPendingStorePersistsAcrossReload(t *testing.T) {
	old := conf.DataDir
	conf.DataDir = t.TempDir()
	t.Cleanup(func() { conf.DataDir = old })

	s := &PendingStore{path: conf.DataDir + "/video_thumb_pending.json", data: map[string]PendingRecord{}}
	s.Add("/dst/a.mp4", "/dst")
	s.Add("/dst/b.mp4", "/dst")

	reloaded := &PendingStore{path: s.path, data: map[string]PendingRecord{}}
	reloaded.load()
	if reloaded.Count() != 2 || !reloaded.Has("/dst/a.mp4") || !reloaded.Has("/dst/b.mp4") {
		t.Fatalf("reload lost records: %+v", reloaded.List())
	}
}

func TestPendingStorePersistsLocalPath(t *testing.T) {
	old := conf.DataDir
	conf.DataDir = t.TempDir()
	t.Cleanup(func() { conf.DataDir = old })

	s := &PendingStore{path: conf.DataDir + "/video_thumb_pending.json", data: map[string]PendingRecord{}}
	s.AddWithLocal("/dst/a.mp4", "/dst", "/src/a.mp4", true)

	reloaded := &PendingStore{path: s.path, data: map[string]PendingRecord{}}
	reloaded.load()
	list := reloaded.List()
	if len(list) != 1 {
		t.Fatalf("reload lost records: %+v", list)
	}
	if list[0].LocalPath != "/src/a.mp4" || !list[0].KeepLocal {
		t.Fatalf("local path not persisted: %+v", list[0])
	}
}
