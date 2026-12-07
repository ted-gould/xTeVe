package m3u

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzMakeInterfaceFromM3U(f *testing.F) {
	// Helper function to add a file to the fuzzing corpus
	addFileToCorpus := func(path string) {
		content, err := os.ReadFile(path)
		if err == nil {
			f.Add(content)
		}
	}

	// Add seed corpus from various m3u files
	addFileToCorpus("test_playlist_1.m3u")

	// Add files from the testdata directory
	testdataDir := "../../testdata"
	addFileToCorpus(filepath.Join(testdataDir, "c-span.us.m3u"))

	benchmarkDir := filepath.Join(testdataDir, "benchmark_m3u")
	addFileToCorpus(filepath.Join(benchmarkDir, "example_fully_populated.m3u"))
	addFileToCorpus(filepath.Join(benchmarkDir, "large.m3u"))
	addFileToCorpus(filepath.Join(benchmarkDir, "medium.m3u"))
	addFileToCorpus(filepath.Join(benchmarkDir, "small.m3u"))
	addFileToCorpus(filepath.Join(benchmarkDir, "tiny.m3u"))

	// Hostile names: tags inside a channel name are data.
	f.Add([]byte("#EXTM3U\n#EXTINF:-1 group-title=\"G\",A #EXTINF:-1,B #EXTGRP:X\nhttp://a/1\n#EXTINF:-1,C\n#EXTGRP:Real\nhttp://a/2\n"))
	f.Add([]byte("#EXTM3U\r\n  #EXTINF:-1 tvg-id=\"x\" tvg-name=\"N\",\r\nhttp://a/1\r\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		channels, err := MakeInterfaceFromM3U(data)
		if err != nil {
			return
		}

		// A channel can only come from an #EXTINF tag at the start of a line,
		// so there can never be more channels than such lines.
		if tags := countLineStartTags(string(data), extinfTag); len(channels) > tags {
			t.Fatalf("%d channels from %d line-start #EXTINF tags", len(channels), tags)
		}
		for i, c := range channels {
			stream, ok := c.(map[string]string)
			if !ok {
				t.Fatalf("channel %d has type %T", i, c)
			}
			if stream["name"] == "" {
				t.Fatalf("channel %d has no name: %v", i, stream)
			}
			for k, v := range stream {
				if strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\n") {
					t.Fatalf("channel %d: %q=%q spans lines", i, k, v)
				}
			}
		}
	})
}

// FuzzSplitChannelBlocks checks that blocks start only at line-start #EXTINF
// tags and that a block never contains another one.
func FuzzSplitChannelBlocks(f *testing.F) {
	f.Add("#EXTM3U\n#EXTINF:-1,A #EXTINF:-1,B\nurl\n \t#EXTINF:-1,C\nurl\n")
	f.Add("#EXTINF#EXTINF\n#EXTINF")
	f.Fuzz(func(t *testing.T, content string) {
		blocks := splitChannelBlocks(content)
		if want := countLineStartTags(content, extinfTag); len(blocks) != want {
			t.Fatalf("%d blocks, %d line-start tags", len(blocks), want)
		}
		for i, b := range blocks {
			if _, rest, ok := strings.Cut(b, "\n"); ok && countLineStartTags(rest, extinfTag) != 0 {
				t.Fatalf("block %d contains another channel: %q", i, b)
			}
			if grp, ok := findExtGrp(b); ok && strings.Contains(grp, "\n") {
				t.Fatalf("block %d: group %q spans lines", i, grp)
			}
		}
	})
}

// countLineStartTags counts lines that begin, after spaces and tabs, with tag.
func countLineStartTags(content, tag string) int {
	n := 0
	for line := range strings.SplitSeq(content, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), tag) {
			n++
		}
	}
	return n
}
