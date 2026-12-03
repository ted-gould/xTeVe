package imgcache

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Image URLs come from untrusted M3U/XMLTV files, so downloads are bounded in
// both size and time.
const (
	maxImageSize    = 10 * 1024 * 1024 // 10MB
	downloadTimeout = 30 * time.Second
)

// allowedImageExts lists the extensions that will be cached. Anything else is
// passed through untouched so that attacker-chosen content types (e.g. .html)
// are never stored and served from xTeVe's own origin.
var allowedImageExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true,
	".svg": true, ".ico": true, ".webp": true, ".bmp": true,
}

// imageExt returns the lower-cased, allow-listed extension of the URL path,
// ignoring query string and fragment, or "" if it is not an allowed image.
func imageExt(src string) string {
	path := src
	if idx := strings.IndexAny(path, "?#"); idx != -1 {
		path = path[:idx]
	}
	ext := strings.ToLower(filepath.Ext(path))
	if !allowedImageExts[ext] {
		return ""
	}
	return ext
}

// Cache : Cache strcut
type Cache struct {
	path     string
	cacheURL string
	caching  bool
	client   *http.Client
	images   map[string]string
	Queue    []string
	Cache    []string
	Image    imageFunc
	sync.RWMutex
}

type imageFunc struct {
	GetURL  func(string) string
	Caching func()
	Remove  func()
}

// New : New cache
func New(path, chacheURL string, caching bool, client *http.Client) (c *Cache, err error) {
	c = &Cache{}

	c.images = make(map[string]string)
	c.path = path
	c.cacheURL = chacheURL
	c.caching = caching
	c.client = client
	if c.client == nil {
		c.client = http.DefaultClient
	}
	c.Queue = []string{}
	c.Cache = []string{}

	c.Image.GetURL = func(src string) (cacheURL string) {
		c.Lock()
		defer c.Unlock()

		src = strings.Trim(src, "\r\n")

		if !c.caching {
			return src
		}

		ext := imageExt(src)
		if len(ext) == 0 {
			return src
		}

		// Optimization: Avoid redundant MD5 calculation and string allocation
		var filename = fmt.Sprintf("%s%s", strToMD5(src), ext)
		if cacheURL, ok := c.images[filename]; ok {
			return cacheURL
		}

		if indexOfString(filename, c.Cache) == -1 {
			if indexOfString(src, c.Queue) == -1 {
				c.Queue = append(c.Queue, src)
			}
		} else {
			c.images[filename] = c.cacheURL + filename
			src = c.cacheURL + filename
		}

		return src
	}

	c.Image.Caching = func() {
		// Snapshot the queue so that slow or hostile image servers do not hold
		// the lock (GetURL is called while generating M3U/XMLTV output).
		c.Lock()
		pending := slices.Clone(c.Queue)
		c.Unlock()

		var done []string
		var cached = make(map[string]string, len(pending))

		for _, src := range pending {
			filename, ok := c.download(src)
			if !ok {
				continue
			}
			cached[filename] = c.cacheURL + filename
			done = append(done, src)
		}

		c.Lock()
		defer c.Unlock()
		maps.Copy(c.images, cached)
		for _, q := range done {
			c.Queue = removeStringFromSlice(q, c.Queue)
		}
	}

	c.Image.Remove = func() {
		c.Lock()
		defer c.Unlock()

		dirEntries, err := os.ReadDir(c.path)
		if err != nil {
			return
		}

		for _, entry := range dirEntries {
			switch c.caching {
			case true:
				if _, ok := c.images[entry.Name()]; !ok {
					os.RemoveAll(c.path + entry.Name())
				}
			case false:
				os.RemoveAll(c.path + entry.Name())
			}
		}
	}

	dirEntries, err := os.ReadDir(c.path)
	if err != nil {
		return
	}

	for _, entry := range dirEntries {
		c.Cache = append(c.Cache, entry.Name())
	}
	return
}

// download fetches src into the cache directory and returns the cache file
// name (not path). The body is size limited and written atomically.
func (c *Cache) download(src string) (filename string, ok bool) {
	ext := imageExt(src)
	if ext == "" {
		return "", false
	}

	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return "", false
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxImageSize {
		return "", false
	}

	filename = strToMD5(src) + ext

	tmp, err := os.CreateTemp(c.path, "tmp_img_*")
	if err != nil {
		return "", false
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename

	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxImageSize+1))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil || n > maxImageSize {
		return "", false
	}

	if err := os.Rename(tmp.Name(), filepath.Join(c.path, filename)); err != nil {
		return "", false
	}
	return filename, true
}
