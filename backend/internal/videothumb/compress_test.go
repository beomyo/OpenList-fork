package videothumb

import (
	"testing"
	"time"
)

// TestCaesiumPathDoesNotDeadlock 覆盖曾经的自死锁：
// caesiumPath 持 caesiumMu 调用 warnCaesiumOnce，后者又去锁同一个 mutex。
// 找不到 caesiumclt 时 caesiumPath 必须能正常返回空串。
func TestCaesiumPathDoesNotDeadlock(t *testing.T) {
	// 让 findCaesium 直接返回空串，避免访问测试环境里不存在的设置数据库。
	caesiumMu.Lock()
	caesiumTool = ""
	caesiumWarned = map[string]bool{}
	caesiumMu.Unlock()
	orig := findCaesiumFn
	findCaesiumFn = func(string) string { return "" }
	t.Cleanup(func() { findCaesiumFn = orig })

	done := make(chan string, 1)
	go func() { done <- caesiumPath() }()
	select {
	case got := <-done:
		if got != "" {
			t.Fatalf("caesiumPath = %q, want empty", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caesiumPath deadlocked")
	}
}
