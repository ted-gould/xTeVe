package src

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"xteve/src/mpegts"
)

// testDeadline is the test-level bound: if the code under test does not
// return by then, the test fails instead of hanging.
const testDeadline = 5 * time.Second

// newStallingServer starts a server running handler. The handler can block on
// the returned channel, which is closed during cleanup before the server shuts
// down so that blocked handlers (and leaked client goroutines) are released.
func newStallingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, release <-chan struct{})) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r, release)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) }) // runs before server.Close (LIFO)
	return server
}

func TestConnectWithRetry_ResponseHeaderTimeout(t *testing.T) {
	t.Setenv("XTEVE_ALLOW_LOOPBACK", "true")

	origTimeout := responseHeaderTimeout
	origRetry := Settings.StreamRetryEnabled
	t.Cleanup(func() {
		responseHeaderTimeout = origTimeout
		Settings.StreamRetryEnabled = origRetry
	})
	responseHeaderTimeout = 200 * time.Millisecond
	Settings.StreamRetryEnabled = false

	server := newStallingServer(t, func(w http.ResponseWriter, r *http.Request, release <-chan struct{}) {
		// Accept the request but never send headers.
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})

	client := newHTTPClientWithTransport(newXTeVeTransport())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		resp, err := ConnectWithRetry(client, req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error from a server that never sends headers")
		}
		if !isResponseHeaderTimeout(err) {
			t.Errorf("isResponseHeaderTimeout(%v) = false, want true", err)
		}
	case <-time.After(testDeadline):
		t.Fatalf("ConnectWithRetry did not return within %s", testDeadline)
	}
}

func TestHandleTSStream_IdleReadTimeout(t *testing.T) {
	t.Setenv("XTEVE_ALLOW_LOOPBACK", "true")

	origIdle := streamIdleReadTimeout
	origBufferSize := Settings.BufferSize
	origRetry := Settings.StreamRetryEnabled
	t.Cleanup(func() {
		streamIdleReadTimeout = origIdle
		Settings.BufferSize = origBufferSize
		Settings.StreamRetryEnabled = origRetry
	})
	streamIdleReadTimeout = 200 * time.Millisecond
	Settings.BufferSize = 1024
	Settings.StreamRetryEnabled = false

	packet := make([]byte, mpegts.PacketSize)
	packet[0] = mpegts.SyncByte
	server := newStallingServer(t, func(w http.ResponseWriter, r *http.Request, release <-chan struct{}) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(packet)
		w.(http.Flusher).Flush()
		// Then stall without closing the connection.
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})

	initBufferVFS(true)
	playlistID := "M1-idle-timeout"
	tmpFolder := "/tmp/xteve_test_ts_idle_timeout/"
	if err := bufferVFS.MkdirAll(tmpFolder, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Cleanup(func() { _ = bufferVFS.RemoveAll(tmpFolder) })

	md5Val, err := getMD5(server.URL)
	if err != nil {
		t.Fatalf("getMD5: %v", err)
	}
	stream := ThisStream{URL: server.URL, Folder: tmpFolder, PlaylistID: playlistID, MD5: md5Val}

	var clients ClientConnection
	clients.Connection = 1
	BufferClients.Store(playlistID+md5Val, &clients)
	t.Cleanup(func() { BufferClients.Delete(playlistID + md5Val) })

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := newHTTPClientWithTransport(newXTeVeTransport()).Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}

	streamErrs := make(chan error, 4)
	addErrorToStream := func(err error) { streamErrs <- err }
	buffer := make([]byte, 1024*Settings.BufferSize)
	var bandwidth BandwidthCalculation
	tmpSegment := 1

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = stream.handleTSStream(t.Context(), resp, 0, playlistID, tmpFolder, &tmpSegment, addErrorToStream, buffer, &bandwidth, 0)
	}()

	select {
	case <-done:
	case <-time.After(testDeadline):
		t.Fatalf("handleTSStream did not return within %s of the upstream stalling", testDeadline)
	}

	select {
	case err := <-streamErrs:
		if !errors.Is(err, errStreamIdleTimeout) {
			t.Errorf("stream error = %v, want errStreamIdleTimeout", err)
		}
	default:
		t.Error("expected the idle timeout to be reported via addErrorToStream")
	}
	if stream.TotalBytesDownloaded != int64(len(packet)) {
		t.Errorf("TotalBytesDownloaded = %d, want %d", stream.TotalBytesDownloaded, len(packet))
	}
}
