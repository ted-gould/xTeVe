package src

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"xteve/src/filecache"
)

// setupWebDAVStatsTest isolates the global state touched by getWebDAVStatus.
func setupWebDAVStatsTest(t *testing.T) string {
	t.Helper()
	tempDir := t.TempDir()
	t.Setenv("SNAP_COMMON", "")

	origFolderCache := System.Folder.Cache
	origFolderData := System.Folder.Data
	origStreamsAll := Data.Streams.All
	origFilesM3U := Settings.Files.M3U

	resetCache := func() {
		filecache.Reset()
		globalFileCache = nil
		globalFileCacheOnce = sync.Once{}
	}
	resetCache()
	ClearWebDAVCache("")

	t.Cleanup(func() {
		System.Folder.Cache = origFolderCache
		System.Folder.Data = origFolderData
		Data.Streams.All = origStreamsAll
		Settings.Files.M3U = origFilesM3U
		ClearWebDAVCache("")
		resetCache()
	})

	System.Folder.Cache = tempDir
	System.Folder.Data = tempDir

	Settings.Files.M3U = map[string]interface{}{
		"hashA": map[string]interface{}{"name": "A"},
		"hashB": map[string]interface{}{"name": "B"},
	}
	Data.Streams.All = []interface{}{
		map[string]string{"_file.m3u.id": "hashA", "group-title": "Movies", "name": "Stream A", "url": "http://example.com/a.mp4"},
		map[string]string{"_file.m3u.id": "hashA", "group-title": "Movies", "name": "Stream B", "url": "http://example.com/b.mkv"},
		map[string]string{"_file.m3u.id": "hashA", "group-title": "", "name": "Stream C", "url": "http://example.com/c.mp4"},
		map[string]string{"_file.m3u.id": "hashA", "group-title": "Live", "name": "Live", "url": "http://example.com/live.m3u8"},
		map[string]string{"_file.m3u.id": "hashB", "group-title": "Movies", "name": "Stream D", "url": "http://example.com/d.mp4"},
		map[string]string{"_file.m3u.id": "unknown", "group-title": "Movies", "name": "Gone", "url": "http://example.com/e.mp4"},
	}
	return tempDir
}

func requestStatus(t *testing.T) APIResponseStruct {
	t.Helper()
	body, _ := json.Marshal(APIRequestStruct{Cmd: "status"})
	req := httptest.NewRequest("POST", "/api/", bytes.NewBuffer(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	API(w, req)

	var resp APIResponseStruct
	if err := json.NewDecoder(w.Result().Body).Decode(&resp); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	return resp
}

func TestAPIStatusWebDAV(t *testing.T) {
	cacheDir := setupWebDAVStatsTest(t)

	resp := requestStatus(t)
	wd := resp.WebDAV
	if wd == nil {
		t.Fatal("status response has no webdav section")
	}
	if wd.Playlists != 2 {
		t.Errorf("Playlists = %d, want 2", wd.Playlists)
	}
	if wd.VODStreams != 4 {
		t.Errorf("VODStreams = %d, want 4", wd.VODStreams)
	}
	// hashA/Movies, hashA/Uncategorized, hashB/Movies
	if wd.Groups != 3 {
		t.Errorf("Groups = %d, want 3", wd.Groups)
	}
	if wd.CacheError != "" {
		t.Errorf("CacheError = %q", wd.CacheError)
	}
	if wd.Cache == nil {
		t.Fatal("status response has no cache stats")
	}
	if wd.Cache.FrontFiles != 0 || wd.Cache.TailFiles != 0 {
		t.Errorf("expected an empty cache, got %+v", *wd.Cache)
	}
	if want := cacheDir + string(os.PathSeparator) + "xteve_cache"; wd.Cache.Dir != want {
		t.Errorf("Cache.Dir = %q, want %q", wd.Cache.Dir, want)
	}
}

func TestWebDAVFilesOpenCounter(t *testing.T) {
	setupWebDAVStatsTest(t)

	before := getWebDAVStatus()
	f, err := (&WebDAVFS{}).OpenFile(t.Context(), "/hashA/"+dirOnDemand+"/Movies/"+dirIndividual+"/Stream A.mp4", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}

	during := getWebDAVStatus()
	if got := during.FilesOpen - before.FilesOpen; got != 1 {
		t.Errorf("FilesOpen delta while open = %d, want 1", got)
	}
	if got := during.FilesOpened - before.FilesOpened; got != 1 {
		t.Errorf("FilesOpened delta = %d, want 1", got)
	}

	_ = f.Close()
	_ = f.Close() // a second Close must not double-decrement

	after := getWebDAVStatus()
	if after.FilesOpen != before.FilesOpen {
		t.Errorf("FilesOpen after close = %d, want %d", after.FilesOpen, before.FilesOpen)
	}
	if after.FilesOpened != during.FilesOpened {
		t.Errorf("FilesOpened changed on close: %d -> %d", during.FilesOpened, after.FilesOpened)
	}
}
