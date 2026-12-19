package local

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func TestGetLocalPath(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "video.mp4")
	if err := os.WriteFile(file, []byte("video"), 0o666); err != nil {
		t.Fatal(err)
	}

	d := &Local{
		Addition: Addition{
			RootPath: driver.RootPath{RootFolderPath: root},
		},
	}
	path, ok := d.GetLocalPath(&model.Object{Path: file, Name: "video.mp4"})
	if !ok || path != filepath.Clean(file) {
		t.Fatalf("GetLocalPath(%q) = %q, %v; want %q, true", file, path, ok, filepath.Clean(file))
	}
	if _, ok := d.GetLocalPath(&model.Object{Path: root, Name: "root", IsFolder: true}); ok {
		t.Fatal("GetLocalPath accepted a directory")
	}

	outside := filepath.Join(t.TempDir(), "outside.mp4")
	if _, ok := d.GetLocalPath(&model.Object{Path: outside, Name: "outside.mp4"}); ok {
		t.Fatalf("GetLocalPath accepted a path outside the root: %q", outside)
	}
}
