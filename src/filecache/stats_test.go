package filecache

import (
	"bytes"
	"testing"
	"time"
)

func TestStats(t *testing.T) {
	t.Setenv("SNAP_COMMON", "")
	t.Setenv("WEBDAV_CACHE_SIZE", "42")
	Reset()
	t.Cleanup(Reset)

	fc, err := GetInstance(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	empty, err := fc.Stats()
	if err != nil {
		t.Fatalf("Stats on empty cache: %v", err)
	}
	if empty.FrontFiles != 0 || empty.TailFiles != 0 || empty.MetadataEntries != 0 {
		t.Errorf("expected empty stats, got %+v", empty)
	}

	now := time.Now()
	if err := fc.SaveFrontData("http://example.com/a.mp4", bytes.NewReader([]byte("aaaa")), Metadata{Size: 4, ModTime: now, CachedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := fc.SaveFrontData("http://example.com/b.mp4", bytes.NewReader(make([]byte, MaxFileSize+10)), Metadata{Size: MaxFileSize + 10, ModTime: now, CachedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := fc.SaveTailData("http://example.com/b.mp4", bytes.NewReader([]byte("tail"))); err != nil {
		t.Fatal(err)
	}
	if err := fc.WriteMetadata("http://example.com/c.mp4", Metadata{URL: "http://example.com/c.mp4", Size: 99, ModTime: now}); err != nil {
		t.Fatal(err)
	}

	got, err := fc.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	want := Stats{
		Dir:             fc.dir,
		MaxItems:        42,
		FrontFiles:      2,
		FrontComplete:   1,
		TailFiles:       1,
		MetadataEntries: 3,
	}
	diskBytes := got.DiskBytes
	got.DiskBytes = 0
	if got != want {
		t.Errorf("Stats mismatch:\nwant %+v\ngot  %+v", want, got)
	}
	if minBytes := int64(4 + MaxFileSize + 4); diskBytes < minBytes {
		t.Errorf("DiskBytes = %d, want at least %d", diskBytes, minBytes)
	}
}
