package videothumb

import (
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func initTestConf(t *testing.T) {
	t.Helper()
	prev := conf.Conf
	if conf.Conf == nil {
		conf.Conf = &conf.Config{}
	}
	t.Cleanup(func() { conf.Conf = prev })
}

// TestAcquireIsNonBlocking 保证复制流程不会因为缩略图队列满而卡住。
func TestAcquireIsNonBlocking(t *testing.T) {
	initTestConf(t)
	startQueue(Config{ImageWorkers: 1}) // 队列深度 3
	depth := cap(pendingSlots)
	if depth < 1 {
		t.Fatalf("unexpected queue depth %d", depth)
	}

	acquired := 0
	for Acquire() {
		acquired++
	}
	if acquired != depth {
		t.Fatalf("acquired %d slots, want %d", acquired, depth)
	}

	// 队列满时必须立刻返回 false，而不是阻塞等待 worker。
	done := make(chan bool, 1)
	go func() { done <- Acquire() }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("acquire succeeded beyond queue depth")
		}
	case <-time.After(time.Second):
		t.Fatal("Acquire blocked when the queue was full")
	}

	// 归还一个位置后又能拿回来。
	Release()
	if !Acquire() {
		t.Fatal("slot was not reusable after release")
	}
	Release()
	for i := 0; i < depth-1; i++ {
		Release()
	}
}

// TestEnqueueDoesNotBlockAndReleasesSlot 保证入队不阻塞，且 worker 处理完会归还位置。
func TestEnqueueDoesNotBlockAndReleasesSlot(t *testing.T) {
	initTestConf(t)
	startQueue(Config{ImageWorkers: 1})
	for i := 0; i < cap(pendingSlots); i++ {
		if !Acquire() {
			t.Fatal("setup: acquire failed")
		}
	}
	// 队列已满时再取一次必然失败；随后释放一个位置并入队一个会被快速丢弃的任务。
	Release()
	if !Acquire() {
		t.Fatal("re-acquire failed")
	}
	Release()

	if !Acquire() {
		t.Fatal("acquire failed")
	}
	// 非视频名：Process 会立即返回，worker 随即归还位置。
	Enqueue(&Job{LocalPath: "/nonexistent/openlist-vthumb-test", VideoName: "test.txt"})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(pendingSlots) < cap(pendingSlots) {
			return // 位置已归还
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("worker did not release the slot; pending=%d", len(pendingSlots))
}
