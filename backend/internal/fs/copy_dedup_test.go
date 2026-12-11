package fs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestSameDuration(t *testing.T) {
	for _, tt := range []struct {
		a, b float64
		want bool
	}{
		{90, 90, true},
		{90, 90.5, true},
		{90, 90.6, true},
		{90, 91, false},
		{90, 92, false},
		{90, 0, false},
		{0, 0, false},
	} {
		if got := sameDuration(tt.a, tt.b); got != tt.want {
			t.Fatalf("sameDuration(%v, %v) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

// setupCopyDedupTestDB 准备一个内存数据库，和 seed 相关测试的写法一致。
func setupCopyDedupTestDB(t *testing.T) {
	t.Helper()
	if conf.Conf == nil {
		conf.Conf = conf.DefaultConfig("data")
	}
	if db.GetDb() == nil {
		memoryDB, err := gorm.Open(sqlite.Open("file:copy_dedup?mode=memory&cache=shared"), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		db.Init(memoryDB)
	}
}

// mountLocal 在虚拟路径上挂载一个本地目录，并写入给定内容的文件。
func mountLocal(t *testing.T, ctx context.Context, mountPath string, files map[string][]byte) {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	addition, err := json.Marshal(map[string]any{"root_folder_path": root, "show_hidden": true})
	if err != nil {
		t.Fatal(err)
	}
	id, err := op.CreateStorage(ctx, model.Storage{MountPath: mountPath, Driver: "Local", Addition: string(addition)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := op.DeleteStorageById(context.Background(), id); err != nil {
			t.Errorf("delete test storage: %v", err)
		}
	})
}

func TestCopyDedupSkipsSameSizeAndDuration(t *testing.T) {
	setupCopyDedupTestDB(t)
	ctx := context.Background()
	base := "/copy-dedup-test"
	mountLocal(t, ctx, base+"/src", map[string][]byte{})
	mountLocal(t, ctx, base+"/dst", map[string][]byte{
		// 时长前缀相同、内容大小一致 → 应判为重复。
		"nested/00.01.30_other-name.mp4": []byte("same-bytes-1"),
		// 时长前缀不同、内容大小一致 → 不重复。
		"00.02.10_longer.mp4": []byte("same-bytes-2"),
		// 大小不同（即使时长前缀一致）→ 不重复。
		"00.01.30_unrelated.mp4": []byte("0123456789abcdef"),
	})

	dedup := NewCopyDedup(ctx, base+"/dst")
	if err := dedup.waitReady(); err != nil {
		t.Fatalf("index build failed: %v", err)
	}
	for _, tt := range []struct {
		name      string
		srcPath   string
		videoName string
		size      int64
		want      bool
	}{
		{
			name:      "same size and duration in nested folder",
			srcPath:   base + "/src/00.01.30_target.mp4",
			videoName: "00.01.30_target.mp4",
			size:      int64(len("same-bytes-1")),
			want:      true,
		},
		{
			name:      "same size but different duration",
			srcPath:   base + "/src/00.03.00_target.mp4",
			videoName: "00.03.00_target.mp4",
			size:      int64(len("same-bytes-2")),
			want:      false,
		},
		{
			name:      "unknown size",
			srcPath:   base + "/src/00.01.30_target.mp4",
			videoName: "00.01.30_target.mp4",
			size:      int64(len("no-such-bytes")),
			want:      false,
		},
		{
			name:      "same duration but different size",
			srcPath:   base + "/src/00.01.30_target.mp4",
			videoName: "00.01.30_target.mp4",
			size:      int64(len("0123456789abcdef")) + 1,
			want:      false,
		},
		{
			name:      "same path is not a duplicate of itself",
			srcPath:   base + "/dst/nested/00.01.30_other-name.mp4",
			videoName: "00.01.30_other-name.mp4",
			size:      int64(len("same-bytes-1")),
			want:      false,
		},
		{
			name:      "non video is never deduped",
			srcPath:   base + "/src/00.01.30_target.txt",
			videoName: "00.01.30_target.txt",
			size:      int64(len("same-bytes-1")),
			want:      false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := dedup.shouldSkip(tt.srcPath, tt.videoName, tt.size); got != tt.want {
				t.Fatalf("shouldSkip = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNewCopyDedupWithoutRequestFlagReturnsNilIndex(t *testing.T) {
	setupCopyDedupTestDB(t)
	ctx := context.Background()
	base := "/copy-dedup-flag"
	mountLocal(t, ctx, base+"/src", map[string][]byte{})
	mountLocal(t, ctx, base+"/dst", map[string][]byte{
		"00.01.30_a.mp4": []byte("payload-bytes"),
	})
	// 未显式开启排重的请求不应创建索引。
	if got := sharedCopyDedup(ctx); got != nil {
		t.Fatal("no shared dedup index expected without request flag")
	}
	// 开启后整次请求共用一份索引，多个文件只扫一遍目标目录。
	reqCtx := ShareCopyDedup(WithCopyDedup(ctx), base+"/dst")
	shared := sharedCopyDedup(reqCtx)
	if shared == nil {
		t.Fatal("shared dedup index not stored in context")
	}
	if err := shared.waitReady(); err != nil {
		t.Fatalf("index build failed: %v", err)
	}
	if !shared.shouldSkip(base+"/src/00.01.30_src.mp4", "00.01.30_src.mp4", int64(len("payload-bytes"))) {
		t.Fatal("shared index should detect the duplicate")
	}
}

func TestCopyDedupMissingDstIsEmpty(t *testing.T) {
	setupCopyDedupTestDB(t)
	ctx := context.Background()
	base := "/copy-dedup-missing"
	mountLocal(t, ctx, base+"/src", map[string][]byte{})
	dedup := NewCopyDedup(ctx, base+"/src/does-not-exist")
	if err := dedup.waitReady(); err != nil {
		t.Fatalf("index build failed: %v", err)
	}
	if dedup.shouldSkip(base+"/src/00.01.30_target.mp4", "00.01.30_target.mp4", 11) {
		t.Fatal("empty destination must not dedup anything")
	}
}
