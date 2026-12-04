package imgcache

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageExt(t *testing.T) {
	tests := map[string]string{
		"http://x/logo.png":             ".png",
		"http://x/logo.PNG?size=1":      ".png",
		"http://x/logo.png?f=/a/b.html": ".png",
		"http://x/evil.html":            "",
		"http://x/noext":                "",
		"http://x/a.svg#frag.html":      ".svg",
	}
	for in, want := range tests {
		if got := imageExt(in); got != want {
			t.Errorf("imageExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCaching(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big.png":
			_, _ = w.Write([]byte(strings.Repeat("A", maxImageSize+1)))
		default:
			_, _ = w.Write([]byte("PNGDATA"))
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir() + string(os.PathSeparator)
	c, err := New(dir, "http://xteve/images/", true, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	good := srv.URL + "/logo.png?x=1"
	big := srv.URL + "/big.png"
	html := srv.URL + "/page.html"

	if got := c.Image.GetURL(good); got != good {
		t.Fatalf("first lookup should return source, got %q", got)
	}
	c.Image.GetURL(big)
	if got := c.Image.GetURL(html); got != html {
		t.Fatalf("non-image should pass through, got %q", got)
	}

	c.Image.Caching()

	want := "http://xteve/images/" + strToMD5(good) + ".png"
	if got := c.Image.GetURL(good); got != want {
		t.Errorf("cached URL = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, strToMD5(good)+".png")); err != nil {
		t.Errorf("cached file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, strToMD5(big)+".png")); !os.IsNotExist(err) {
		t.Errorf("oversize image must not be cached: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("expected exactly one file in cache dir, got %d", len(entries))
	}
}
