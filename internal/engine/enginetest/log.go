package enginetest

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

// Log is a log that several can write to and a test can wait on.
type Log struct {
	Hook func(string) // if set, sees each Write before the writer goes on

	mu      sync.Mutex
	b       bytes.Buffer
	changed chan struct{} // closed and replaced by each Write
}

func NewLog() *Log { return &Log{changed: make(chan struct{})} }

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.changed)
	l.changed = make(chan struct{})
	if l.Hook != nil {
		l.Hook(string(p))
	}
	return l.b.Write(p)
}

func (l *Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Wait blocks until s is in the log n times.
func (l *Log) Wait(t *testing.T, s string, n int) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		l.mu.Lock()
		found, changed := strings.Count(l.b.String(), s), l.changed
		l.mu.Unlock()
		if found >= n {
			return
		}
		select {
		case <-changed:
		case <-timeout:
			t.Fatalf("%q is in the log %d times, want %d:\n%s", s, found, n, l)
		}
	}
}
