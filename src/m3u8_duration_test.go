package src

import (
	"testing"
	"time"
)

func TestParseM3U8ParameterSegmentDuration(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		want    float64
		wantErr bool
	}{
		{name: "decimal", line: "#EXTINF:10.0,", want: 10},
		{name: "integer", line: "#EXTINF:10,", want: 10},
		{name: "no comma", line: "#EXTINF:10", want: 10},
		{name: "with title", line: "#EXTINF:10.0,title", want: 10},
		{name: "zero", line: "#EXTINF:0,", want: 0},
		{name: "upper bound", line: "#EXTINF:60,", want: maxHLSSegmentDuration},
		{name: "above bound clamped", line: "#EXTINF:61.5,", want: maxHLSSegmentDuration},
		{name: "huge clamped", line: "#EXTINF:1e308,", want: maxHLSSegmentDuration},
		{name: "NaN", line: "#EXTINF:NaN,", wantErr: true},
		{name: "+Inf", line: "#EXTINF:+Inf,", wantErr: true},
		{name: "-Inf", line: "#EXTINF:-Inf,", wantErr: true},
		{name: "Inf", line: "#EXTINF:Inf,", wantErr: true},
		{name: "negative", line: "#EXTINF:-5,", wantErr: true},
		{name: "empty", line: "#EXTINF:,", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var segment Segment
			var stream ThisStream
			var sequence int64

			err := parseM3U8Parameter(tc.line, &segment, &stream, &sequence)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseM3U8Parameter(%q) returned nil error, duration %v", tc.line, segment.Duration)
				}
				if segment.Duration != 0 {
					t.Fatalf("parseM3U8Parameter(%q) set duration %v on error, want 0", tc.line, segment.Duration)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseM3U8Parameter(%q) returned error: %v", tc.line, err)
			}
			if segment.Duration != tc.want {
				t.Fatalf("parseM3U8Parameter(%q) duration = %v, want %v", tc.line, segment.Duration, tc.want)
			}
		})
	}
}

// TestParseM3U8HugeDurationReturnsPromptly ensures an untrusted playlist with
// an absurd #EXTINF value cannot stall the noNewSegment wait loop.
func TestParseM3U8HugeDurationReturnsPromptly(t *testing.T) {
	initBufferVFS(true)

	oldMax := maxHLSSegmentDuration
	oldDebug := System.Flag.Debug
	t.Cleanup(func() {
		maxHLSSegmentDuration = oldMax
		System.Flag.Debug = oldDebug
	})
	// Shrink the bound so the clamped wait (half a segment) stays short.
	maxHLSSegmentDuration = 1
	System.Flag.Debug = 0

	folder := "/tmp/xteve_test_m3u8_huge_duration/"
	if err := bufferVFS.MkdirAll(folder, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Cleanup(func() { _ = bufferVFS.RemoveAll(folder) })

	stream := ThisStream{
		URLStreamingServer: "http://example.com",
		Folder:             folder,
		Status:             true, // already streaming: no new segment triggers the wait
		LastSequence:       10,
		Body:               "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:1e308,\n/seg1.ts\n",
	}

	done := make(chan error, 1)
	go func() { done <- ParseM3U8(&stream) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ParseM3U8 returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		// Unblock the stuck goroutine so it does not outlive the test.
		_ = bufferVFS.RemoveAll(folder)
		t.Fatal("ParseM3U8 blocked on a playlist with #EXTINF:1e308")
	}
}
