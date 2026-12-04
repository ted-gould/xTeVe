package src

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// imageHandlerCase describes one of the two image-serving handlers under test.
type imageHandlerCase struct {
	name    string
	prefix  string
	handler http.HandlerFunc
	folder  *string
}

func imageHandlerCases() []imageHandlerCase {
	return []imageHandlerCase{
		{name: "Images", prefix: "/images/", handler: Images, folder: &System.Folder.ImagesCache},
		{name: "DataImages", prefix: "/data_images/", handler: DataImages, folder: &System.Folder.ImagesUpload},
	}
}

// setupImageFolder points the handler's folder at a fresh temp directory
// (with trailing separator, as the handlers concatenate folder + name),
// creates a PNG file and a subdirectory, and restores the folder on cleanup.
func setupImageFolder(t *testing.T, folder *string) (dir string, content []byte) {
	t.Helper()
	original := *folder
	t.Cleanup(func() { *folder = original })

	dir = t.TempDir()
	*folder = dir + string(os.PathSeparator)

	content = []byte("\x89PNG\r\n\x1a\nfake-png-payload")
	if err := os.WriteFile(filepath.Join(dir, "logo.png"), content, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	return dir, content
}

func serveImage(h http.HandlerFunc, target string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func TestImageHandlersServeFile(t *testing.T) {
	for _, tc := range imageHandlerCases() {
		t.Run(tc.name, func(t *testing.T) {
			_, content := setupImageFolder(t, tc.folder)

			rr := serveImage(tc.handler, tc.prefix+"logo.png", nil)

			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rr.Code, http.StatusOK)
			}
			if got := rr.Header().Get("Content-Type"); got != "image/png" {
				t.Errorf("Content-Type = %q, want %q", got, "image/png")
			}
			if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
				t.Errorf("Content-Security-Policy = %q, want it to contain sandbox", csp)
			}
			if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := rr.Body.String(); got != string(content) {
				t.Errorf("body = %q, want %q", got, content)
			}
		})
	}
}

func TestImageHandlersRangeRequest(t *testing.T) {
	for _, tc := range imageHandlerCases() {
		t.Run(tc.name, func(t *testing.T) {
			_, content := setupImageFolder(t, tc.folder)

			rr := serveImage(tc.handler, tc.prefix+"logo.png", http.Header{"Range": {"bytes=0-3"}})

			if rr.Code != http.StatusPartialContent {
				t.Fatalf("status = %d, want %d", rr.Code, http.StatusPartialContent)
			}
			if got := rr.Body.String(); got != string(content[:4]) {
				t.Errorf("body = %q, want %q", got, content[:4])
			}
			if got := rr.Header().Get("Content-Type"); got != "image/png" {
				t.Errorf("Content-Type = %q, want %q", got, "image/png")
			}
		})
	}
}

func TestImageHandlersPathTraversal(t *testing.T) {
	targets := []string{
		"../../etc/passwd",
		"..%2F..%2Fetc%2Fpasswd",
		"%2e%2e%2f%2e%2e%2fetc%2fpasswd",
	}
	for _, tc := range imageHandlerCases() {
		for _, target := range targets {
			t.Run(tc.name+"/"+target, func(t *testing.T) {
				setupImageFolder(t, tc.folder)

				rr := serveImage(tc.handler, tc.prefix+target, nil)

				if rr.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want %d", rr.Code, http.StatusNotFound)
				}
				if strings.Contains(rr.Body.String(), "root:") {
					t.Errorf("response leaked file content: %q", rr.Body.String())
				}
			})
		}
	}
}

func TestImageHandlersDirectory(t *testing.T) {
	for _, tc := range imageHandlerCases() {
		for _, target := range []string{"subdir", "subdir/", "."} {
			t.Run(tc.name+"/"+target, func(t *testing.T) {
				setupImageFolder(t, tc.folder)

				rr := serveImage(tc.handler, tc.prefix+target, nil)

				if rr.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want %d", rr.Code, http.StatusNotFound)
				}
			})
		}
	}
}

func TestImageHandlersMissingFile(t *testing.T) {
	for _, tc := range imageHandlerCases() {
		t.Run(tc.name, func(t *testing.T) {
			setupImageFolder(t, tc.folder)

			rr := serveImage(tc.handler, tc.prefix+"missing.png", nil)

			if rr.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d", rr.Code, http.StatusNotFound)
			}
		})
	}
}
