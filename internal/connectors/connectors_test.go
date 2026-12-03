package connectors

import (
	"strings"
	"testing"
)

// A CI log's end, without a terminal's codes, and the state of all checks.
func TestLogTailAndOverall(t *testing.T) {
	if got := LogTail([]byte("\x1b[31mred\x1b[0m\r\nline\n")); got != "red\nline\n" {
		t.Errorf("short = %q", got)
	}
	long := strings.Repeat("noise\n", 5000) + "the error\n"
	if got := LogTail([]byte(long)); len(got) > MaxLogTail+10 || !strings.HasPrefix(got, "[…]\nnoise\n") || !strings.HasSuffix(got, "the error\n") {
		t.Errorf("long = %d bytes, %q…", len(got), got[:20])
	}
	for want, checks := range map[string][]Check{
		"none":    nil,
		"success": {{State: "success"}},
		"pending": {{State: "success"}, {State: "pending"}},
		"failure": {{State: "pending"}, {State: "failure"}},
	} {
		if got := Overall(checks); got != want {
			t.Errorf("Overall(%v) = %s", checks, got)
		}
	}
}
