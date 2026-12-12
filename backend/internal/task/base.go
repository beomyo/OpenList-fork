package task

import (
	"context"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/tache"
)

type TaskExtension struct {
	tache.Base
	Creator    *model.User
	StartTime  *time.Time `json:"start_time,omitempty"`
	EndTime    *time.Time `json:"end_time,omitempty"`
	TotalBytes int64
	// Skipped 表示任务没有真正传输（例如复制排重跳过已有视频）。
	// 这类任务照常算作成功，但界面要能区分「完成」与「跳过」。
	Skipped bool
	ApiUrl  string

	// speed 是当前传输速度（字节/秒），只用于展示，不参与持久化。
	speed *SpeedMeter
	// doneBytes 是本次运行已传输的字节数，重试时归零。
	doneBytesMu sync.Mutex
	doneBytes   int64
}

func (t *TaskExtension) SetCtx(ctx context.Context) {
	if t.Creator != nil {
		ctx = context.WithValue(ctx, conf.UserKey, t.Creator)
	}
	if len(t.ApiUrl) > 0 {
		ctx = context.WithValue(ctx, conf.ApiUrlKey, t.ApiUrl)
	}
	t.Base.SetCtx(ctx)
}

func (t *TaskExtension) SetCreator(creator *model.User) {
	t.Creator = creator
	t.Persist()
}

func (t *TaskExtension) GetCreator() *model.User {
	return t.Creator
}

func (t *TaskExtension) SetStartTime(startTime time.Time) {
	t.StartTime = &startTime
}

func (t *TaskExtension) GetStartTime() *time.Time {
	return t.StartTime
}

func (t *TaskExtension) SetEndTime(endTime time.Time) {
	t.EndTime = &endTime
}

func (t *TaskExtension) GetEndTime() *time.Time {
	return t.EndTime
}

func (t *TaskExtension) ClearEndTime() {
	t.EndTime = nil
}

func (t *TaskExtension) SetTotalBytes(totalBytes int64) {
	t.TotalBytes = totalBytes
}

func (t *TaskExtension) GetTotalBytes() int64 {
	return t.TotalBytes
}

// SetSkipped 标记任务是被跳过而不是真正执行。跳过不会写回持久化数据：
// 恢复后的任务重新运行即可，跳过的结论依赖当次的目标目录状态。
func (t *TaskExtension) SetSkipped(skipped bool) {
	t.Skipped = skipped
}

func (t *TaskExtension) GetSkipped() bool {
	return t.Skipped
}

// SpeedMeter 返回任务的速度计，必要时创建；多个协程可同时使用。
func (t *TaskExtension) SpeedMeter() *SpeedMeter {
	t.doneBytesMu.Lock()
	defer t.doneBytesMu.Unlock()
	if t.speed == nil {
		t.speed = NewSpeedMeter()
	}
	return t.speed
}

// GetSpeed 返回当前传输速度（字节/秒）。
func (t *TaskExtension) GetSpeed() float64 {
	t.doneBytesMu.Lock()
	speed := t.speed
	t.doneBytesMu.Unlock()
	if speed == nil {
		return 0
	}
	return speed.Get()
}

// SetDoneBytes 记录已传输字节数（累计），同时更新速度计。
func (t *TaskExtension) SetDoneBytes(bytes int64) {
	t.doneBytesMu.Lock()
	t.doneBytes = bytes
	speed := t.speed
	if speed == nil {
		speed = NewSpeedMeter()
		t.speed = speed
	}
	t.doneBytesMu.Unlock()
	speed.Update(bytes)
}

// GetDoneBytes 返回本次运行已传输的字节数。
func (t *TaskExtension) GetDoneBytes() int64 {
	t.doneBytesMu.Lock()
	defer t.doneBytesMu.Unlock()
	return t.doneBytes
}

// ResetTransferStats 在每次真正开始传输前清空速度与进度统计。
func (t *TaskExtension) ResetTransferStats() {
	t.doneBytesMu.Lock()
	t.doneBytes = 0
	t.speed = NewSpeedMeter()
	t.doneBytesMu.Unlock()
}

// SetProgressBytes 按「已传输字节 / 总字节」设置进度，并更新速度。
// 总字节未知（<=0）时只更新速度，不改进度。
func (t *TaskExtension) SetProgressBytes(done, total int64) {
	t.SetDoneBytes(done)
	if total > 0 {
		t.SetProgress(float64(done) / float64(total) * 100)
	}
}

func (t *TaskExtension) SetRetry(retry int, maxRetry int) {
	t.Base.SetRetry(retry, maxRetry)
	if retry > 0 || !conf.Conf.Tasks.AllowRetryCanceled || t.Ctx() == nil {
		return
	}
	select {
	case <-t.Ctx().Done():
		ctx, cancel := context.WithCancel(context.Background())
		t.SetCtx(ctx)
		t.SetCancelFunc(cancel)
	default:
	}
}

type TaskExtensionInfo interface {
	tache.TaskWithInfo
	GetCreator() *model.User
	GetStartTime() *time.Time
	GetEndTime() *time.Time
	GetTotalBytes() int64
	// 以下用于在任务列表里展示速度、已传字节与「跳过」状态。
	GetSpeed() float64
	GetDoneBytes() int64
	GetSkipped() bool
}
