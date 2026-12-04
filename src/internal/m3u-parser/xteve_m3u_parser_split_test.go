package m3u

import (
	"slices"
	"testing"
)

// A literal "#EXTINF" that does not begin a line is data (e.g. an untrusted
// channel name) and must not start a new channel block.
func TestMakeInterfaceFromM3U_MidLineEXTINF(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantNames []string
		wantURLs  []string
	}{
		{
			name: "in name and attribute",
			input: "#EXTM3U\n" +
				"#EXTINF:0 tvg-id=\"a\" tvg-name=\"A #EXTINF:0,B\",A #EXTINF:0,B\n" +
				"http://example.com/a\n" +
				"#EXTINF:0 tvg-id=\"c\",C\n" +
				"http://example.com/c\n",
			wantNames: []string{"A #EXTINF:0,B", "C"},
			wantURLs:  []string{"http://example.com/a", "http://example.com/c"},
		},
		{
			name: "CRLF and indented line starts",
			input: "#EXTM3U\r\n" +
				"  #EXTINF:0,One #EXTINF:-1,Two\r\n" +
				"http://example.com/1\r\n" +
				"\t#EXTINF:0,Three\r\n" +
				"http://example.com/3\r\n",
			wantNames: []string{"One #EXTINF:-1,Two", "Three"},
			wantURLs:  []string{"http://example.com/1", "http://example.com/3"},
		},
		{
			name:      "first line is EXTINF",
			input:     "#EXTINF:0,First\nhttp://example.com/f\n#EXTM3U\n",
			wantNames: []string{"First"},
			wantURLs:  []string{"http://example.com/f"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			streams, err := MakeInterfaceFromM3U([]byte(tt.input))
			if err != nil {
				t.Fatalf("MakeInterfaceFromM3U: %v", err)
			}
			names := make([]string, 0, len(streams))
			urls := make([]string, 0, len(streams))
			for _, s := range streams {
				m := s.(map[string]string)
				names = append(names, m["name"])
				urls = append(urls, m["url"])
			}
			if !slices.Equal(names, tt.wantNames) {
				t.Errorf("names = %q, want %q", names, tt.wantNames)
			}
			if !slices.Equal(urls, tt.wantURLs) {
				t.Errorf("urls = %q, want %q", urls, tt.wantURLs)
			}
		})
	}
}

// A literal "#EXTGRP:" that does not begin a line is data and must not set
// the group of this channel or of later channels without a group-title.
func TestMakeInterfaceFromM3U_MidLineEXTGRP(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantGroups []string
	}{
		{
			name: "in name and attribute",
			input: "#EXTM3U\n" +
				"#EXTINF:0 tvg-name=\"A #EXTGRP:Evil\",A #EXTGRP:Evil\n" +
				"http://example.com/a\n" +
				"#EXTINF:0,B\n" +
				"http://example.com/b\n",
			wantGroups: []string{"", ""},
		},
		{
			name: "in URL line",
			input: "#EXTM3U\n" +
				"#EXTINF:0,A\n" +
				"http://example.com/a?x=#EXTGRP:Evil\n" +
				"#EXTINF:0,B\n" +
				"http://example.com/b\n",
			wantGroups: []string{"", ""},
		},
		{
			name: "line-start EXTGRP still applies and is inherited",
			input: "#EXTM3U\r\n" +
				"#EXTINF:0,A\r\n" +
				"  #EXTGRP:News\r\n" +
				"http://example.com/a\r\n" +
				"#EXTINF:0,B\r\n" +
				"http://example.com/b\r\n" +
				"#EXTINF:0 group-title=\"Own\",C\r\n" +
				"http://example.com/c\r\n",
			wantGroups: []string{"News", "News", "Own"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			streams, err := MakeInterfaceFromM3U([]byte(tt.input))
			if err != nil {
				t.Fatalf("MakeInterfaceFromM3U: %v", err)
			}
			groups := make([]string, 0, len(streams))
			for _, s := range streams {
				groups = append(groups, s.(map[string]string)["group-title"])
			}
			if !slices.Equal(groups, tt.wantGroups) {
				t.Errorf("groups = %q, want %q", groups, tt.wantGroups)
			}
		})
	}
}
