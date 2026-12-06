package src

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// A malformed segment URL in an untrusted M3U8 must produce an error, not a
// nil-pointer panic in the streaming goroutine.
func TestHandleHLSStream_MalformedSegmentURL(t *testing.T) {
	os.Setenv("XTEVE_ALLOW_LOOPBACK", "true")
	t.Cleanup(func() { os.Unsetenv("XTEVE_ALLOW_LOOPBACK") })

	initBufferVFS(true)
	tmpFolder := "/tmp/xteve_test_hls_malformed/"
	if err := bufferVFS.MkdirAll(tmpFolder, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bufferVFS.RemoveAll(tmpFolder) })

	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\nhttp://%zz/seg.ts\n#EXT-X-ENDLIST\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(playlist)),
	}

	stream := ThisStream{Folder: tmpFolder}
	seg := 1
	var errs []error
	err := stream.handleHLSStream(t.Context(), resp, 0, "p", tmpFolder, &seg, func(e error) { errs = append(errs, e) }, "http://example.invalid/list.m3u8", &BandwidthCalculation{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(errs) == 0 {
		t.Fatal("expected the malformed segment URL to be reported as an error")
	}
	if seg != 1 {
		t.Errorf("no segment should have been written, tmpSegment=%d", seg)
	}
}

func TestProcessStreamingServerResponse_MalformedURL(t *testing.T) {
	initBufferVFS(true)
	stream := ThisStream{}
	seg := 1
	var errs []error
	_, err := processStreamingServerResponse(t.Context(), &stream, "http://%zz/", 0, "p", "/tmp/x/", &seg, func(e error) { errs = append(errs, e) }, make([]byte, 1024), &BandwidthCalculation{})
	if err == nil {
		t.Fatal("expected error for malformed URL")
	}
}

func TestReadLimitedSegment(t *testing.T) {
	orig := maxSegmentDownloadSize
	maxSegmentDownloadSize = 8
	t.Cleanup(func() { maxSegmentDownloadSize = orig })

	if b, err := readLimitedSegment(strings.NewReader("12345678")); err != nil || len(b) != 8 {
		t.Fatalf("exact-size segment: got %d bytes, err %v", len(b), err)
	}
	if _, err := readLimitedSegment(strings.NewReader("123456789")); err == nil {
		t.Fatal("expected error for oversize segment")
	}
}

func TestContentDispositionFilename(t *testing.T) {
	tests := map[string]string{
		"":                                       "",
		"attachment; filename":                   "", // used to panic
		"attachment; filename=":                  "",
		`attachment; filename="list.m3u"`:        "list.m3u",
		`attachment; filename="../../etc/x.m3u"`: "x.m3u",
		`attachment; filename="..\\..\\x.m3u"`:   "x.m3u",
		`attachment; filename=".."`:              "",
		"attachment; filename=\"\x00\"":          "", // found by FuzzContentDispositionFilename
		"attachment; filename=\"a\x1bb.m3u\"":    "",
	}
	for in, want := range tests {
		if got := contentDispositionFilename(in); got != want {
			t.Errorf("contentDispositionFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDownloadFileFromServer_BadContentDisposition(t *testing.T) {
	os.Setenv("XTEVE_ALLOW_LOOPBACK", "true")
	t.Cleanup(func() { os.Unsetenv("XTEVE_ALLOW_LOOPBACK") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", "attachment; filename")
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	t.Cleanup(srv.Close)

	name, body, err := downloadFileFromServer(t.Context(), srv.URL+"/playlist.m3u?token=1")
	if err != nil {
		t.Fatal(err)
	}
	if name != "playlist.m3u" || string(body) != "#EXTM3U\n" {
		t.Errorf("got name %q body %q", name, body)
	}
}

// Provider URLs carry credentials and getProviderData logs the returned
// error, so no error from downloadFileFromServer may contain them.
func TestDownloadFileFromServer_ErrorsRedactURL(t *testing.T) {
	os.Setenv("XTEVE_ALLOW_LOOPBACK", "true")
	t.Cleanup(func() { os.Unsetenv("XTEVE_ALLOW_LOOPBACK") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken" {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("short"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	for _, raw := range []string{
		"http://user:hunter2@" + host + "/list.m3u?password=hunter2",
		"http://user:hunter2@" + host + "/broken?password=hunter2",
		"http://user:hunter2@127.0.0.1:1/list.m3u?password=hunter2",
		"http://user:hunter2@%zz/list.m3u?password=hunter2",
	} {
		_, _, err := downloadFileFromServer(t.Context(), raw)
		if err == nil {
			t.Errorf("%s: expected an error", redactURL(raw))
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error leaks the credentials: %v", err)
		}
	}
}

func TestExtractGZIP_DecompressionLimit(t *testing.T) {
	orig := maxProviderDownloadSize
	maxProviderDownloadSize = 1024
	t.Cleanup(func() { maxProviderDownloadSize = orig })

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(bytes.Repeat([]byte("A"), 4096))
	_ = zw.Close()

	if _, err := extractGZIP(buf.Bytes(), "bomb.gz"); err == nil {
		t.Fatal("expected error for oversize decompressed data")
	}

	buf.Reset()
	zw = gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("#EXTM3U\n"))
	_ = zw.Close()
	body, err := extractGZIP(buf.Bytes(), "ok.gz")
	if err != nil || string(body) != "#EXTM3U\n" {
		t.Fatalf("got %q, %v", body, err)
	}
}

func TestConnectWithRetry_AcceptsPartialContent(t *testing.T) {
	os.Setenv("XTEVE_ALLOW_LOOPBACK", "true")
	t.Cleanup(func() { os.Unsetenv("XTEVE_ALLOW_LOOPBACK") })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
	}))
	t.Cleanup(srv.Close)

	req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL, nil)
	req.Header.Set("Range", "bytes=10-")
	resp, err := ConnectWithRetry(NewHTTPClient(), req)
	if err != nil {
		t.Fatalf("206 should be accepted: %v", err)
	}
	resp.Body.Close()
}
