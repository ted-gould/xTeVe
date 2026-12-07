package src

// Fuzz targets for the code that talks HTTP to untrusted upstream servers:
// provider downloads, HLS playlists and segments, and MPEG-TS streams.
//
// fuzzUpstream is a raw TCP server that answers every request with fuzzed
// bytes, so the fuzzer controls the status line, headers, Content-Length,
// chunking and body. While a target runs, every dial made by NewHTTPClient
// goes to it, whatever the host in the URL (including redirect targets and
// URLs read from fuzzed playlists), so fuzzing never reaches the network.
//
// To fuzz one target:
//
//	go test ./src -run '^$' -fuzz '^FuzzDownloadFileFromServer$' -fuzztime 60s

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xteve/src/mpegts"
)

// fuzzCallBudget is how long one call into the code under test may take. All
// upstream reads must be bounded; a slower call means a wait an upstream
// server can stretch.
const fuzzCallBudget = 10 * time.Second

// startFuzzWatchdog crashes the fuzz worker with every goroutine's stack if
// the call under test has not returned within fuzzCallBudget. Go's fuzzer has
// no per-input timeout of its own: a hang would stall the run silently, while
// a crash makes it record the input as a failure. Call the returned func when
// the call returns.
func startFuzzWatchdog(name string) (stop func()) {
	timer := time.AfterFunc(fuzzCallBudget, func() {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		panic(fmt.Sprintf("%s did not return within %s; an upstream server can stall it.\n%s", name, fuzzCallBudget, buf[:n]))
	})
	return func() { timer.Stop() }
}

type fuzzUpstream struct {
	ln       net.Listener
	response atomic.Pointer[[]byte]
}

// newFuzzUpstream starts the server and routes every NewHTTPClient dial to it
// until the fuzz target ends.
func newFuzzUpstream(f *testing.F) *fuzzUpstream {
	f.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.Fatal(err)
	}
	u := &fuzzUpstream{ln: ln}
	go u.serve()
	f.Cleanup(func() { ln.Close() })

	addr := ln.Addr().String()
	transport := newXTeVeTransport()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}

	getXTeVeTransport() // make sure the once has run so it cannot overwrite ours
	orig := xTeVeTransport
	xTeVeTransport = transport
	f.Cleanup(func() {
		transport.CloseIdleConnections()
		xTeVeTransport = orig
	})
	return u
}

func (u *fuzzUpstream) set(raw []byte) { u.response.Store(&raw) }

func (u *fuzzUpstream) serve() {
	for {
		conn, err := u.ln.Accept()
		if err != nil {
			return
		}
		go u.handle(conn)
	}
}

func (u *fuzzUpstream) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(fuzzCallBudget))
	if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
		return // e.g. a TLS ClientHello for an https:// URL
	}
	if raw := u.response.Load(); raw != nil {
		_, _ = conn.Write(*raw)
	}
}

// rawResponse builds a well-formed HTTP/1.1 response for the seed corpus.
func rawResponse(status int, headers map[string]string, body string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	for k, v := range headers {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	if _, ok := headers["Content-Length"]; !ok {
		if _, chunked := headers["Transfer-Encoding"]; !chunked {
			fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
		}
	}
	b.WriteString("\r\n")
	b.WriteString(body)
	return b.Bytes()
}

// quietFuzzLogs keeps log output off the console while fuzzing, sets the
// debug level (3 exercises every logging path that can carry a URL) and
// returns a check that fails if the planted secret reached the web log.
func quietFuzzLogs(f *testing.F, debugLevel int) func(*testing.T) {
	f.Helper()
	origOut := log.Writer()
	origDebug := System.Flag.Debug
	origEntries := Settings.LogEntriesRAM
	log.SetOutput(io.Discard)
	System.Flag.Debug = debugLevel
	Settings.LogEntriesRAM = 100000
	f.Cleanup(func() {
		log.SetOutput(origOut)
		System.Flag.Debug = origDebug
		Settings.LogEntriesRAM = origEntries
	})

	return func(t *testing.T) {
		t.Helper()
		WebScreenLog.Mu.Lock()
		logs := WebScreenLog.Log
		WebScreenLog.Log = nil
		WebScreenLog.Mu.Unlock()
		for _, line := range logs {
			if strings.Contains(line, fuzzSecret) {
				t.Fatalf("credential leaked into the log: %q", line)
			}
		}
	}
}

// setFuzzStreamSettings disables stream retries (whose sleeps are seconds
// long) for the rest of the fuzz target.
func setFuzzStreamSettings(f *testing.F) {
	f.Helper()
	orig := Settings
	f.Cleanup(func() { Settings = orig })
	Settings.StreamRetryEnabled = false
	Settings.StreamMaxRetries = 0
	Settings.UserAgent = "xTeVe-Fuzz"
}

const fuzzProviderURL = "http://user:" + fuzzSecret + "@provider.example/get/list.m3u?token=" + fuzzSecret

// FuzzDownloadFileFromServer answers a provider download with arbitrary bytes
// and checks the size limit, the filename sanitizing and that neither the
// returned error nor the log carries the credentials in the provider URL.
func FuzzDownloadFileFromServer(f *testing.F) {
	f.Add(rawResponse(200, nil, "#EXTM3U\n"))
	f.Add(rawResponse(200, map[string]string{"Content-Disposition": `attachment; filename="../../x.m3u"`}, "#EXTM3U\n"))
	f.Add(rawResponse(200, map[string]string{"Content-Disposition": "attachment; filename"}, ""))
	f.Add(rawResponse(200, map[string]string{"Content-Length": "10"}, strings.Repeat("A", 5000)))
	f.Add(rawResponse(200, map[string]string{"Content-Length": "999999999999"}, "short"))
	f.Add(rawResponse(200, map[string]string{"Transfer-Encoding": "chunked"}, "5\r\nhello\r\nFFFFFFFF\r\n"))
	f.Add(rawResponse(302, map[string]string{"Location": "http://other.example/elsewhere?token=" + fuzzSecret}, ""))
	f.Add(rawResponse(404, nil, "not found"))
	f.Add(rawResponse(500, nil, ""))
	f.Add([]byte("HTTP/1.1 200 OK\r\nContent-Length: -1\r\n\r\n"))
	f.Add([]byte("garbage"))
	f.Add([]byte{})

	up := newFuzzUpstream(f)
	checkLogs := quietFuzzLogs(f, 3)
	setFuzzStreamSettings(f)
	origLimit := maxProviderDownloadSize
	maxProviderDownloadSize = 4096
	f.Cleanup(func() { maxProviderDownloadSize = origLimit })

	f.Fuzz(func(t *testing.T, raw []byte) {
		if bytes.Contains(raw, []byte(fuzzSecret)) {
			return // the server may echo it; only our own leaks count
		}
		up.set(raw)
		ctx, cancel := context.WithTimeout(t.Context(), 2*fuzzCallBudget)
		defer cancel()

		stop := startFuzzWatchdog("downloadFileFromServer")
		name, body, err := downloadFileFromServer(ctx, fuzzProviderURL)
		stop()
		checkLogs(t)

		if err != nil {
			if strings.Contains(err.Error(), fuzzSecret) {
				t.Fatalf("error carries the provider credentials: %v", err)
			}
			return
		}
		if int64(len(body)) > maxProviderDownloadSize {
			t.Fatalf("accepted %d bytes, limit is %d", len(body), maxProviderDownloadSize)
		}
		checkSafeFilename(t, name, false)
	})
}

// FuzzHandleHLSStream feeds an arbitrary playlist to handleHLSStream and
// answers every segment request with arbitrary bytes. It checks the segment
// size limit, that the call is bounded in time and that segment URLs carrying
// credentials are not logged or reported.
func FuzzHandleHLSStream(f *testing.F) {
	tsSegment := string(bytes.Repeat([]byte{mpegts.SyncByte}, mpegts.PacketSize))
	for _, pl := range m3u8Seeds {
		f.Add(pl, rawResponse(200, map[string]string{"Content-Type": "video/mp2t"}, tsSegment))
	}
	f.Add(m3u8Seeds[0], rawResponse(200, nil, strings.Repeat("X", 5000)))
	f.Add(m3u8Seeds[0], rawResponse(200, map[string]string{"Transfer-Encoding": "chunked"}, "1\r\nA\r\n"))
	f.Add(m3u8Seeds[0], rawResponse(404, nil, ""))
	f.Add(m3u8Seeds[0], rawResponse(301, map[string]string{"Location": "/seg1.ts"}, ""))
	f.Add(m3u8Seeds[0], []byte{})
	f.Add("#EXTM3U\n#EXTINF:1,\nhttp://%zz/seg.ts\n#EXTINF:1,\nhttps://tls.example/seg.ts\n", []byte{})

	up := newFuzzUpstream(f)
	checkLogs := quietFuzzLogs(f, 3)
	setFuzzStreamSettings(f)
	initBufferVFS(true)

	origSeg, origPlaylist := maxSegmentDownloadSize, maxPlaylistDownloadSize
	origRetry, origPoll := hlsSegmentRetryDelay, hlsPlaylistPollInterval
	maxSegmentDownloadSize = 2048
	maxPlaylistDownloadSize = 64 * 1024
	hlsSegmentRetryDelay = 0
	hlsPlaylistPollInterval = 0
	f.Cleanup(func() {
		maxSegmentDownloadSize, maxPlaylistDownloadSize = origSeg, origPlaylist
		hlsSegmentRetryDelay, hlsPlaylistPollInterval = origRetry, origPoll
	})

	const tmpFolder = "/tmp/xteve_fuzz_hls/"
	const currentURL = "http://origin.example/live/index.m3u8?token=" + fuzzSecret

	f.Fuzz(func(t *testing.T, playlist string, segment []byte) {
		if strings.Contains(playlist, fuzzSecret) || bytes.Contains(segment, []byte(fuzzSecret)) || strings.Count(playlist, "\n") > 100 {
			return
		}
		up.set(segment)
		playlist = plantSegmentSecrets(playlist)

		_ = bufferVFS.RemoveAll(tmpFolder)
		if err := bufferVFS.MkdirAll(tmpFolder, 0755); err != nil {
			t.Fatal(err)
		}

		var reported []error
		stream := ThisStream{
			URL:                currentURL,
			URLStreamingServer: "http://origin.example",
			Folder:             tmpFolder,
		}
		resp := &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(strings.NewReader(playlist))}
		tmpSegment := 1

		ctx, cancel := context.WithTimeout(t.Context(), 2*fuzzCallBudget)
		defer cancel()
		stop := startFuzzWatchdog("handleHLSStream")
		_ = stream.handleHLSStream(ctx, resp, 0, "fuzz", tmpFolder, &tmpSegment, func(e error) { reported = append(reported, e) }, currentURL, &BandwidthCalculation{})
		stop()
		checkLogs(t)

		for _, e := range reported {
			if strings.Contains(e.Error(), fuzzSecret) {
				t.Fatalf("stream error carries a credential: %v", e)
			}
		}
		for i := 1; i < tmpSegment; i++ {
			info, err := bufferVFS.Stat(fmt.Sprintf("%s%d.ts", tmpFolder, i))
			if err != nil {
				t.Fatalf("segment %d was counted but not written: %v", i, err)
			}
			if info.Size() > maxSegmentDownloadSize {
				t.Fatalf("segment %d is %d bytes, limit is %d", i, info.Size(), maxSegmentDownloadSize)
			}
		}
	})
}

// plantSegmentSecrets appends a credential to the query string of every URI
// line of a playlist, the way tokenized CDN URLs look.
func plantSegmentSecrets(playlist string) string {
	lines := strings.Split(playlist, "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			lines[i] = trimmed + "?token=" + fuzzSecret
		}
	}
	return strings.Join(lines, "\n")
}

// fuzzChunkReader returns the data in reads of varying size, so packets are
// split across reads the way a network connection splits them.
type fuzzChunkReader struct {
	data  []byte
	sizes []byte
	n     int
}

func (r *fuzzChunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	size := len(r.data)
	if len(r.sizes) > 0 {
		size = int(r.sizes[r.n%len(r.sizes)])*3 + 1
		r.n++
	}
	size = min(size, len(p), len(r.data))
	copy(p, r.data[:size])
	r.data = r.data[size:]
	return size, nil
}

// FuzzHandleTSStream feeds an arbitrary MPEG-TS body, split into arbitrary
// reads, through handleTSStream with arbitrary reconnect state. Every buffered
// segment must consist of whole packets that start with the sync byte, no
// more packets than the stream contains may be written, and without reconnect
// state none may be dropped.
func FuzzHandleTSStream(f *testing.F) {
	pcrPacket := func(pcrBase byte, flags byte) []byte {
		p := make([]byte, mpegts.PacketSize)
		p[0], p[3], p[4], p[5], p[6] = mpegts.SyncByte, 0x30, 7, flags, pcrBase
		return p
	}
	plain := make([]byte, mpegts.PacketSize)
	plain[0] = mpegts.SyncByte

	var stream bytes.Buffer
	for i := range 12 {
		stream.Write(pcrPacket(byte(i), 0x10))
		stream.Write(plain)
	}
	f.Add(stream.Bytes(), []byte{50, 1, 80}, int64(0), uint16(0))
	f.Add(stream.Bytes(), []byte{}, int64(5*(1<<25)*300), uint16(1))
	f.Add(append([]byte("junk\x47junk"), stream.Bytes()...), []byte{0}, int64(0), uint16(0))
	f.Add(append(pcrPacket(9, 0x90), plain...), []byte{62}, int64(1<<40), uint16(3))
	f.Add(bytes.Repeat([]byte{mpegts.SyncByte}, 1000), []byte{7}, int64(0), uint16(0))

	// No URLs pass through here, and debug logging per segment would dominate
	// the run time.
	checkLogs := quietFuzzLogs(f, 0)
	setFuzzStreamSettings(f)
	Settings.BufferSize = 1 // 1 KB segments, so most inputs span several
	initBufferVFS(true)

	const playlistID = "fuzzTS"
	const tmpFolder = "/tmp/xteve_fuzz_ts/"
	md5, err := getMD5("fuzz")
	if err != nil {
		f.Fatal(err)
	}
	BufferClients.Store(playlistID+md5, &ClientConnection{Connection: 1})
	f.Cleanup(func() { BufferClients.Delete(playlistID + md5) })

	f.Fuzz(func(t *testing.T, data, sizes []byte, lastPCR int64, afterPCR uint16) {
		_ = bufferVFS.RemoveAll(tmpFolder)
		if err := bufferVFS.MkdirAll(tmpFolder, 0755); err != nil {
			t.Fatal(err)
		}

		stream := ThisStream{
			Folder:              tmpFolder,
			PlaylistID:          playlistID,
			MD5:                 md5,
			LastPCR:             lastPCR,
			PacketsAfterLastPCR: int(afterPCR),
		}
		body := &fuzzChunkReader{data: data, sizes: sizes}
		resp := &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(body)}
		tmpSegment := 1
		buffer := make([]byte, 4096)

		stop := startFuzzWatchdog("handleTSStream")
		_, _ = stream.handleTSStream(t.Context(), resp, 0, playlistID, tmpFolder, &tmpSegment, func(error) {}, buffer, &BandwidthCalculation{}, 0)
		stop()
		checkLogs(t)

		written := checkTSSegments(t, tmpFolder, tmpSegment)
		want := countTSPackets(data)
		if written > want {
			t.Fatalf("wrote %d packets, the stream has %d", written, want)
		}
		if lastPCR <= 0 && written != want {
			t.Fatalf("wrote %d packets, the stream has %d and there was no reconnect state", written, want)
		}
	})
}

// checkTSSegments verifies the buffered segment files and returns the number
// of packets they hold.
func checkTSSegments(t *testing.T, folder string, lastSegment int) int {
	t.Helper()
	packets := 0
	for i := 1; i <= lastSegment; i++ {
		file, err := bufferVFS.Open(fmt.Sprintf("%s%d.ts", folder, i))
		if err != nil {
			continue // the last segment file exists only if data followed
		}
		content, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(content)%mpegts.PacketSize != 0 {
			t.Fatalf("segment %d is %d bytes, not a whole number of packets", i, len(content))
		}
		for off := 0; off < len(content); off += mpegts.PacketSize {
			if content[off] != mpegts.SyncByte {
				t.Fatalf("segment %d: packet at offset %d does not start with the sync byte", i, off)
			}
		}
		packets += len(content) / mpegts.PacketSize
	}
	return packets
}

// countTSPackets parses the whole stream in one go, as the reference for the
// chunked parse inside handleTSStream.
func countTSPackets(data []byte) int {
	parser := mpegts.NewParser()
	_, _ = parser.Write(data)
	packet := make([]byte, mpegts.PacketSize)
	n := 0
	for parser.NextInto(packet) == nil {
		n++
	}
	return n
}
