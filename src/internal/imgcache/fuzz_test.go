package imgcache

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// FuzzImageExt checks that only allow-listed extensions are ever returned, so
// attacker-chosen types such as .html are never cached and served by xTeVe.
func FuzzImageExt(f *testing.F) {
	for _, s := range []string{"http://x/logo.png", "http://x/a.html?x=.png", "http://x/a.svg#.html", "http://x/a.PnG", "http://x/.png", "http://x/a.png/", "http://x/a.png%00.html"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		ext := imageExt(src)
		if ext != "" && !allowedImageExts[ext] {
			t.Fatalf("imageExt(%q) = %q, not allow-listed", src, ext)
		}
	})
}

// FuzzDownload answers an image download with arbitrary bytes (status line,
// headers, body) and checks that only a complete, allow-listed file named
// after the source URL is left in the cache folder, with no temporary files.
func FuzzDownload(f *testing.F) {
	f.Add("/logo.png", []byte("HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nPNG!"))
	f.Add("/logo.png", []byte("HTTP/1.1 200 OK\r\nContent-Length: 99999999999\r\n\r\nshort"))
	f.Add("/logo.svg", []byte("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\n<svg\r\n0\r\n\r\n"))
	f.Add("/page.html", []byte("HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\n<html>"))
	f.Add("/logo.png", []byte("HTTP/1.1 302 Found\r\nLocation: /evil.html\r\n\r\n"))
	f.Add("/logo.png", []byte("HTTP/1.1 500 Oops\r\n\r\n"))
	f.Add("/logo.png", []byte("garbage"))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { ln.Close() })
	var response atomic.Pointer[[]byte]
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				_, _ = conn.Write(*response.Load())
			}()
		}
	}()

	// Every dial goes to the fuzz server, whatever the host, so redirects
	// never reach the network.
	addr := ln.Addr().String()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
	}}

	f.Fuzz(func(t *testing.T, path string, raw []byte) {
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \r\n") {
			return
		}
		src := "http://images.example" + path
		response.Store(&raw)

		dir := t.TempDir()
		c := &Cache{path: dir, client: client}
		start := time.Now()
		name, ok := c.download(src)
		if elapsed := time.Since(start); elapsed > 15*time.Second {
			t.Fatalf("download took %s", elapsed)
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			if len(entries) != 0 {
				t.Fatalf("failed download left %d files behind", len(entries))
			}
			return
		}
		if want := strToMD5(src) + imageExt(src); name != want || imageExt(src) == "" {
			t.Fatalf("cached %q as %q, want %q", src, name, want)
		}
		if len(entries) != 1 || entries[0].Name() != name {
			t.Fatalf("cache folder holds %v, want only %q", entries, name)
		}
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Size() > maxImageSize {
			t.Fatalf("cached file: %v, %v", info, err)
		}
	})
}
