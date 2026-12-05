package videothumb

import (
	"context"
	"sync"
	"testing"
)

// scanRunner.processAll 的队列计数必须自洽：派出多少就消费多少，
// 否则前端「排队」会显示负数。
func TestProcessAllQueueCounters(t *testing.T) {
	r := &scanRunner{cfg: Config{ImageWorkers: 2}, resumeCh: make(chan struct{}, 1)}
	r.current.Store("")
	tasks := []videoTask{{Path: "/a.mp4", Name: "a.mp4"}, {Path: "/b.mp4", Name: "b.mp4"}}
	r.stats.TotalTasks.Store(int64(len(tasks)))

	// 直接跑 processAll：processVideo 会因存储不存在而失败，但计数逻辑仍应正确。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = r.processAll(ctx, tasks)
	}()
	wg.Wait()

	if got := r.stats.Active.Load(); got != 0 {
		t.Fatalf("处理结束后 Active 应为 0，实际 %d", got)
	}
	if got := r.stats.Queued.Load(); got != 0 {
		t.Fatalf("处理结束后 Queued 应为 0，实际 %d", got)
	}
	if got := r.stats.Done.Load(); got != int64(len(tasks)) {
		t.Fatalf("Done 应等于任务数 %d，实际 %d", len(tasks), got)
	}
	st := r.State()
	if st.Processed != int64(len(tasks)) {
		t.Fatalf("State.Processed 应为 %d，实际 %d", len(tasks), st.Processed)
	}
	if st.TotalTasks != int64(len(tasks)) {
		t.Fatalf("State.TotalTasks 应为 %d，实际 %d", len(tasks), st.TotalTasks)
	}
}
