// Package logbuf keeps a small in-memory ring of the most recent log entries so
// the admin UI can show live server logs without reading the log file (the file
// may be disabled, rotated, or not writable). It never touches disk.
package logbuf

import (
	"sync"
	"time"
)

// Entry is one captured log line.
type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

const capacity = 300

var (
	mu      sync.RWMutex
	entries = make([]Entry, 0, capacity)
)

// Append adds one entry, dropping the oldest when the ring is full.
func Append(level, message string) {
	if message == "" {
		return
	}
	mu.Lock()
	if len(entries) >= capacity {
		copy(entries, entries[len(entries)-capacity+1:])
		entries = entries[:capacity-1]
	}
	entries = append(entries, Entry{Time: time.Now(), Level: level, Message: message})
	mu.Unlock()
}

// Recent returns up to limit newest entries (oldest first).
func Recent(limit int) []Entry {
	mu.RLock()
	defer mu.RUnlock()
	if limit <= 0 || limit > len(entries) {
		limit = len(entries)
	}
	out := make([]Entry, limit)
	copy(out, entries[len(entries)-limit:])
	return out
}

// Reset drops every captured entry (used when logging is turned off so no
// traces stay in memory either).
func Reset() {
	mu.Lock()
	entries = entries[:0]
	mu.Unlock()
}
