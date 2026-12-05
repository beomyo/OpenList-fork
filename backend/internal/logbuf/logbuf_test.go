package logbuf

import (
	"fmt"
	"testing"
)

func TestAppendKeepsNewestEntries(t *testing.T) {
	Reset()
	for i := 0; i < capacity+50; i++ {
		Append("info", fmt.Sprintf("line-%d", i))
	}
	got := Recent(0)
	if len(got) != capacity {
		t.Fatalf("expected %d entries, got %d", capacity, len(got))
	}
	if got[len(got)-1].Message != fmt.Sprintf("line-%d", capacity+49) {
		t.Fatalf("newest entry not kept: %q", got[len(got)-1].Message)
	}
	if got[0].Message != fmt.Sprintf("line-%d", 50) {
		t.Fatalf("oldest kept entry wrong: %q", got[0].Message)
	}
}

func TestRecentLimitAndReset(t *testing.T) {
	Reset()
	for i := 0; i < 10; i++ {
		Append("warn", fmt.Sprintf("w%d", i))
	}
	if got := Recent(3); len(got) != 3 || got[2].Message != "w9" {
		t.Fatalf("limit not applied: %+v", got)
	}
	Reset()
	if got := Recent(0); len(got) != 0 {
		t.Fatalf("reset did not clear buffer: %+v", got)
	}
	Append("error", "")
	if got := Recent(0); len(got) != 0 {
		t.Fatalf("empty message must be ignored: %+v", got)
	}
}
