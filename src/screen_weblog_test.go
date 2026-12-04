package src

import (
	"strings"
	"testing"
)

// TestWebScreenLogIsPlainText verifies log lines for the web UI are stored as
// plain text. The UI renders them as text, so HTML entities would be shown
// literally, and log lines carry untrusted data (file paths, provider data).
func TestWebScreenLogIsPlainText(t *testing.T) {
	originalLog := WebScreenLog.Log
	originalDebug := System.Flag.Debug
	originalEntries := Settings.LogEntriesRAM
	t.Cleanup(func() {
		WebScreenLog.Mu.Lock()
		WebScreenLog.Log = originalLog
		WebScreenLog.Mu.Unlock()
		System.Flag.Debug = originalDebug
		Settings.LogEntriesRAM = originalEntries
	})
	WebScreenLog.Mu.Lock()
	WebScreenLog.Log = nil
	WebScreenLog.Mu.Unlock()
	System.Flag.Debug = 1
	Settings.LogEntriesRAM = 500

	showInfo("Check File:/tmp/a <b>b</b>.m3u")
	showDebug("Debug Line:x y", 1)

	WebScreenLog.Mu.Lock()
	defer WebScreenLog.Mu.Unlock()
	if len(WebScreenLog.Log) != 2 {
		t.Fatalf("got %d log entries, want 2: %q", len(WebScreenLog.Log), WebScreenLog.Log)
	}
	for _, entry := range WebScreenLog.Log {
		if strings.Contains(entry, "&nbsp;") {
			t.Errorf("log entry contains HTML entities: %q", entry)
		}
	}
	if !strings.HasSuffix(WebScreenLog.Log[0], "Check File:             /tmp/a <b>b</b>.m3u") {
		t.Errorf("unexpected info entry: %q", WebScreenLog.Log[0])
	}
}
