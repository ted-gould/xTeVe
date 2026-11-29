package src

import (
	"os"
	"sync/atomic"

	"xteve/src/filecache"
)

// webdavCounters tracks WebDAV activity since the process started.
var webdavCounters struct {
	filesOpen        atomic.Int64 // stream files currently open by WebDAV clients
	filesOpened      atomic.Int64 // stream files opened in total
	cacheFrontHits   atomic.Int64 // reads served from the front (start of file) cache
	cacheTailHits    atomic.Int64 // reads served from the tail (end of file) cache
	upstreamRequests atomic.Int64 // reads that had to be fetched from the provider
}

// WebDAVStatusStruct : WebDAV information returned by the "status" API command
type WebDAVStatusStruct struct {
	Playlists        int64 `json:"playlists"`
	VODStreams       int64 `json:"streams.vod"`
	Groups           int64 `json:"groups"`
	MetadataCached   int64 `json:"metadata.memory"`
	FilesOpen        int64 `json:"files.open"`
	FilesOpened      int64 `json:"files.opened"`
	CacheFrontHits   int64 `json:"cache.hits.front"`
	CacheTailHits    int64 `json:"cache.hits.tail"`
	UpstreamRequests int64 `json:"upstream.requests"`
	CacheDisabled    bool  `json:"cache.disabled"`

	Cache      *filecache.Stats `json:"cache,omitempty"`
	CacheError string           `json:"cache.error,omitempty"`
}

// getWebDAVStatus collects the WebDAV metrics exposed through the status API.
func getWebDAVStatus() *WebDAVStatusStruct {
	st := &WebDAVStatusStruct{
		Playlists:        int64(len(Settings.Files.M3U)),
		FilesOpen:        webdavCounters.filesOpen.Load(),
		FilesOpened:      webdavCounters.filesOpened.Load(),
		CacheFrontHits:   webdavCounters.cacheFrontHits.Load(),
		CacheTailHits:    webdavCounters.cacheTailHits.Load(),
		UpstreamRequests: webdavCounters.upstreamRequests.Load(),
		CacheDisabled:    os.Getenv("XTEVE_DISABLE_CACHE") != "",
	}
	st.VODStreams, st.Groups = countWebDAVStreams()
	st.MetadataCached = countWebDAVMetadata()

	fc := getFileCache()
	if fc == nil {
		st.CacheError = "file cache unavailable"
		return st
	}
	cs, err := fc.Stats()
	if err != nil {
		st.CacheError = err.Error()
	}
	st.Cache = &cs
	return st
}

// countWebDAVStreams counts the VOD streams and distinct (playlist, group)
// directories that WebDAV exposes, mirroring getGroupsForHash.
func countWebDAVStreams() (vod, groups int64) {
	type groupKey struct{ hash, group string }
	seen := make(map[groupKey]struct{})

	for _, s := range Data.Streams.All {
		stream, ok := s.(map[string]string)
		if !ok {
			continue
		}
		hash := stream["_file.m3u.id"]
		if _, ok := Settings.Files.M3U[hash]; !ok {
			continue
		}
		if !isVOD(stream) {
			continue
		}
		vod++
		g := stream["group-title"]
		if g == "" {
			g = "Uncategorized"
		}
		seen[groupKey{hash, g}] = struct{}{}
	}
	return vod, int64(len(seen))
}

// countWebDAVMetadata returns how many files have their size and modification
// time held in the in-memory WebDAV metadata cache.
func countWebDAVMetadata() int64 {
	webdavCacheMutex.RLock()
	defer webdavCacheMutex.RUnlock()
	var n int64
	for _, hc := range webdavCache {
		if hc != nil {
			n += int64(len(hc.FileMetadata))
		}
	}
	return n
}
