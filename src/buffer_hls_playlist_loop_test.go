package src

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avfs/avfs/vfs/memfs"
)

// hlsLoopHarness holds the global state needed to drive processSegments
// directly against a test HTTP server.
type hlsLoopHarness struct {
	stream     ThisStream
	playlistID string
	streamID   int
	tmpFolder  string
	errs       []error
}

func newHLSLoopHarness(t *testing.T, name, streamURL, serverURL string) *hlsLoopHarness {
	t.Helper()
	t.Setenv("XTEVE_ALLOW_LOOPBACK", "true")

	oldSettings := Settings
	oldVFS := bufferVFS
	t.Cleanup(func() {
		Settings = oldSettings
		bufferVFS = oldVFS
	})
	bufferVFS = memfs.New()
	Settings.UserAgent = "xTeVe-Test"
	Settings.BufferSize = 1024

	h := &hlsLoopHarness{playlistID: "M-" + name, streamID: 0, tmpFolder: "/xteve_" + name + "/"}
	if err := bufferVFS.MkdirAll(h.tmpFolder, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	h.stream = ThisStream{
		URL:                streamURL,
		URLStreamingServer: serverURL,
		Folder:             h.tmpFolder,
		PlaylistID:         h.playlistID,
		MD5:                name + "md5",
		Segment:            []Segment{{URL: streamURL}},
	}

	playlist := &Playlist{
		Folder:     h.tmpFolder,
		PlaylistID: h.playlistID,
		Streams:    map[int]ThisStream{h.streamID: h.stream},
		Clients:    map[int]ThisClient{},
	}
	BufferInformation.Store(h.playlistID, playlist)
	BufferClients.Store(h.playlistID+h.stream.MD5, &ClientConnection{Connection: 1})
	t.Cleanup(func() {
		BufferInformation.Delete(h.playlistID)
		BufferClients.Delete(h.playlistID + h.stream.MD5)
	})
	return h
}

// run drives processSegments with a test-level deadline so that a looping
// implementation fails the test instead of hanging it.
func (h *hlsLoopHarness) run(t *testing.T, deadline time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var tmpSegment = 1
	var bandwidth = BandwidthCalculation{Start: time.Now()}
	buffer := make([]byte, 1024*Settings.BufferSize)
	addErr := func(err error) { h.errs = append(h.errs, err) }

	done := make(chan error, 1)
	go func() {
		done <- processSegments(ctx, &h.stream, h.streamID, h.playlistID, h.tmpFolder, &tmpSegment, addErr, buffer, &bandwidth)
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(deadline):
		// Stop the runaway goroutine before failing.
		BufferClients.Delete(h.playlistID + h.stream.MD5)
		cancel()
		<-done
		t.Fatalf("processSegments did not return within %v", deadline)
		return nil
	}
}

// TestProcessSegmentsSelfReferencingMasterPlaylist verifies that an untrusted
// master playlist whose only variant points back at itself is detected and
// aborted instead of being fetched forever.
func TestProcessSegmentsSelfReferencingMasterPlaylist(t *testing.T) {
	var requests atomic.Int32
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n/master.m3u8\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/master.m3u8" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte(master))
	}))
	t.Cleanup(server.Close)

	h := newHLSLoopHarness(t, "hlsloop", server.URL+"/master.m3u8", server.URL)

	err := h.run(t, 10*time.Second)
	if err == nil {
		t.Fatalf("processSegments returned nil, want a playlist loop error (requests=%d)", requests.Load())
	}
	if got, limit := requests.Load(), int32(maxPlaylistHops+1); got > limit {
		t.Errorf("server saw %d requests, want at most %d", got, limit)
	}
	if len(h.errs) == 0 {
		t.Errorf("expected the error to be reported via addErrorToStream")
	}
}

// TestProcessSegmentsMasterMediaSegmentChain verifies that a well-formed
// master -> media playlist -> TS segment chain still produces a segment.
func TestProcessSegmentsMasterMediaSegmentChain(t *testing.T) {
	const tsContent = "some ts segment data"
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n/media.m3u8\n"
	media := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\nsegment1.ts\n#EXT-X-ENDLIST\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(master))
		case r.URL.Path == "/media.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(media))
		case strings.HasSuffix(r.URL.Path, ".ts"):
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte(tsContent))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	h := newHLSLoopHarness(t, "hlschain", server.URL+"/master.m3u8", server.URL)

	if err := h.run(t, 10*time.Second); err != nil {
		t.Fatalf("processSegments returned error: %v (reported: %v)", err, h.errs)
	}
	if len(h.errs) != 0 {
		t.Fatalf("unexpected errors reported: %v", h.errs)
	}

	data, err := bufferVFS.ReadFile(h.tmpFolder + "1.ts")
	if err != nil {
		t.Fatalf("segment 1.ts was not written: %v", err)
	}
	if string(data) != tsContent {
		t.Errorf("segment content = %q, want %q", data, tsContent)
	}
}
