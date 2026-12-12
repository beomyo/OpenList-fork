package task

import (
	"io"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// fakeStreamer 是最小的 model.FileStreamer 实现，只用于测试包装器。
type fakeStreamer struct {
	io.Reader
	utils.Closers
}

func (f *fakeStreamer) GetSize() int64            { return 10 }
func (f *fakeStreamer) GetName() string           { return "fake" }
func (f *fakeStreamer) ModTime() time.Time        { return time.Time{} }
func (f *fakeStreamer) CreateTime() time.Time     { return time.Time{} }
func (f *fakeStreamer) IsDir() bool               { return false }
func (f *fakeStreamer) GetHash() utils.HashInfo   { return utils.HashInfo{} }
func (f *fakeStreamer) GetID() string             { return "" }
func (f *fakeStreamer) GetPath() string           { return "" }
func (f *fakeStreamer) GetMimetype() string       { return "" }
func (f *fakeStreamer) NeedStore() bool           { return false }
func (f *fakeStreamer) IsForceStreamUpload() bool { return false }
func (f *fakeStreamer) GetExist() model.Obj       { return nil }
func (f *fakeStreamer) SetExist(model.Obj)        {}
func (f *fakeStreamer) RangeRead(http_range.Range) (io.Reader, error) {
	return nil, nil
}
func (f *fakeStreamer) CacheFullAndWriter(*model.UpdateProgress, io.Writer) (model.File, error) {
	return nil, nil
}
func (f *fakeStreamer) GetFile() model.File { return nil }
func (f *fakeStreamer) Close() error        { return nil }
