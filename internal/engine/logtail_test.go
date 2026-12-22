package engine

import (
	"fmt"
	"strings"
	"testing"
)

func TestLogTail(t *testing.T) {
	var l LogTail
	var want string
	for i := range tailLines + 3 {
		line := fmt.Sprintf("line %d\n", i)
		fmt.Fprint(&l, line)
		if i >= 3 {
			want += line
		}
	}
	if got := l.String(); got != want || strings.Count(got, "\n") != tailLines {
		t.Errorf("got %q, want %q", got, want)
	}
	l.Clear()
	fmt.Fprint(&l, "after\n")
	if got := l.String(); got != "after\n" {
		t.Errorf("after Clear: %q", got)
	}
}
