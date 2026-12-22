package engine

import (
	"strings"
	"sync"
)

// LogTail keeps the last 20 lines of the log that Start writes, which is a line
// per Write. They can be read while the engine runs.
type LogTail struct {
	mu    sync.Mutex
	lines []string
}

func (l *LogTail) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(p))
	if len(l.lines) > tailLines {
		l.lines = l.lines[1:]
	}
	return len(p), nil
}

// Clear forgets the lines so far.
func (l *LogTail) Clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = nil
}

func (l *LogTail) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "")
}
