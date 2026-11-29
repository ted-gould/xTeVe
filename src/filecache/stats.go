package filecache

import (
	"os"
)

// Stats is a point-in-time summary of the cache contents.
type Stats struct {
	Dir               string `json:"dir"`
	MaxItems          int    `json:"max.items"`
	FrontFiles        int64  `json:"files.front"`
	FrontComplete     int64  `json:"files.front.complete"`
	TailFiles         int64  `json:"files.tail"`
	MetadataEntries   int64  `json:"metadata.entries"`
	DiskBytes         int64  `json:"disk.bytes"`
	DownloadsInFlight int64  `json:"downloads.inflight"`
}

// Stats returns counts of cached entries and the bytes the cache directory uses on disk.
func (c *FileCache) Stats() (Stats, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()

	st := Stats{
		Dir:               c.dir,
		MaxItems:          getMaxCacheItems(),
		DownloadsInFlight: c.downloadsInFlight.Load(),
	}

	err := c.db.QueryRow(`
		SELECT
			COALESCE(SUM(CASE WHEN substr(hash, -5) = '_tail' THEN 0 ELSE 1 END), 0),
			COALESCE(SUM(CASE WHEN substr(hash, -5) != '_tail' AND complete THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN substr(hash, -5) = '_tail' THEN 1 ELSE 0 END), 0)
		FROM cache_files
	`).Scan(&st.FrontFiles, &st.FrontComplete, &st.TailFiles)
	if err != nil {
		return st, err
	}

	if err := c.db.QueryRow(`SELECT COUNT(*) FROM metadata`).Scan(&st.MetadataEntries); err != nil {
		return st, err
	}

	st.DiskBytes = dirSize(c.dir)
	return st, nil
}

// dirSize sums the sizes of the regular files directly inside dir (the cache is flat).
func dirSize(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
	}
	return total
}
