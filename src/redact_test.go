package src

import (
	"io"
	"log"
	"os"
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "http://example.com/live/stream.m3u8", "http://example.com/live/stream.m3u8"},
		{"userinfo", "http://user:pass@example.com:8080/live/1.ts", "http://example.com:8080/live/1.ts"},
		{"userinfo no password", "http://user@example.com/a", "http://example.com/a"},
		{"query tokens", "https://cdn.example.com/seg/1.ts?token=SECRET&expires=123", "https://cdn.example.com/seg/1.ts?token=REDACTED&expires=REDACTED"},
		{"query without value", "http://example.com/a?flag", "http://example.com/a?flag=REDACTED"},
		{"fragment", "http://example.com/a.ts?sig=SECRET#frag-SECRET", "http://example.com/a.ts?sig=REDACTED"},
		{"invalid", "http://%zz/", redactedURLPlaceholder},
		{"non-http scheme", "rtmp://user:pw@media.example.com/app/key?auth=SECRET", "rtmp://media.example.com/app/key?auth=REDACTED"},
		{"udp scheme", "udp://@239.0.0.1:1234", "udp://239.0.0.1:1234"},
		{"empty", "", ""},
		{"malformed query escape", "http://example.com/a?tok%zz=SECRET", "http://example.com/a?tok%zz=REDACTED"},
		{"relative path", "/seg1.ts?token=SECRET", "/seg1.ts?token=REDACTED"},
		{"empty authority path", "//@//u:p@evil/x?k=SECRET", "/.//u:p@evil/x?k=REDACTED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := redactURL(tt.in)
			if got != tt.want {
				t.Errorf("redactURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if strings.Contains(got, "SECRET") || strings.Contains(got, "pass") {
				t.Errorf("redactURL(%q) leaked a secret: %q", tt.in, got)
			}
		})
	}
}

// captureLogs runs fn and returns everything written to stdout, the standard
// logger and the web UI log while it ran.
func captureLogs(t *testing.T, fn func()) string {
	t.Helper()

	WebScreenLog.Mu.Lock()
	oldLog := WebScreenLog.Log
	WebScreenLog.Log = nil
	WebScreenLog.Mu.Unlock()

	oldEntries := Settings.LogEntriesRAM
	Settings.LogEntriesRAM = 10000

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	oldLogOutput := log.Writer()
	log.SetOutput(w)

	t.Cleanup(func() {
		os.Stdout = oldStdout
		log.SetOutput(oldLogOutput)
		Settings.LogEntriesRAM = oldEntries
		WebScreenLog.Mu.Lock()
		WebScreenLog.Log = oldLog
		WebScreenLog.Mu.Unlock()
	})

	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()

	fn()

	w.Close()
	os.Stdout = oldStdout
	log.SetOutput(oldLogOutput)
	stdout := <-done

	WebScreenLog.Mu.Lock()
	webLog := strings.Join(WebScreenLog.Log, "\n")
	WebScreenLog.Mu.Unlock()

	return stdout + "\n" + webLog
}

func TestParseM3U8_DebugLogRedactsTokens(t *testing.T) {
	oldDebug := System.Flag.Debug
	oldInfo := System.Flag.Info
	oldBuffer := Settings.BufferSize
	t.Cleanup(func() {
		System.Flag.Debug = oldDebug
		System.Flag.Info = oldInfo
		Settings.BufferSize = oldBuffer
	})
	System.Flag.Debug = 3
	Settings.BufferSize = 1

	stream := ThisStream{}
	stream.URLStreamingServer = "http://example.com"
	stream.M3U8URL = "http://user:hunter2@example.com/live/index.m3u8?token=SECRET"
	stream.Body = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:1\n" +
		"#EXTINF:2.0,\nhttp://cdn.example.com/seg1.ts?token=SECRET\n" +
		"#EXTINF:2.0,\nhttp://cdn.example.com/seg2.ts?token=SECRET\n" +
		"#EXTINF:2.0,\nseg3.ts?token=SECRET\n"

	var parseErr error
	out := captureLogs(t, func() {
		parseErr = ParseM3U8(&stream)
	})
	if parseErr != nil {
		t.Fatalf("ParseM3U8: %v", parseErr)
	}

	if !strings.Contains(out, "M3U8") {
		t.Fatalf("expected an M3U8 debug summary in the log, got:\n%s", out)
	}
	for _, secret := range []string{"SECRET", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Errorf("log output contains %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "REDACTED") {
		t.Errorf("expected redacted URLs in log summary, got:\n%s", out)
	}
}
