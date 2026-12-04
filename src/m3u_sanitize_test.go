package src

import (
	"bytes"
	"strings"
	"testing"

	"xteve/src/internal/imgcache"
	m3u "xteve/src/internal/m3u-parser"
)

// hostileM3UValues are untrusted names/groups/logos that try to break the
// #EXTINF attribute syntax or inject extra playlist lines.
var hostileM3UValues = []struct {
	name, group, tvgID, logo string
	wantName, wantGroup      string
}{
	{`Quote "Channel"`, `Group "A"`, `id"1`, `http://logo/a".png`, `Quote 'Channel'`, `Group 'A'`},
	{"Evil\" group-title=\"x\nhttp://evil/stream\n#EXTVLCOPT:http-user-agent=x", "Grp\r\nhttp://evil/2", "id\n2", "http://logo/b.png\r\nhttp://evil/3", "Evil' group-title='x http://evil/stream #EXTVLCOPT:http-user-agent=x", "Grp  http://evil/2"},
	{"Comma, Channel", "Group, B", "id,3", "http://logo/c.png", "Comma, Channel", "Group, B"},
	{"CR\ronly", "LF\nonly", "id4", "", "CR only", "LF only"},
}

func setupM3USanitizeGlobals(t *testing.T) {
	t.Helper()
	oldSource := Settings.EpgSource
	oldChannels := Data.XEPG.Channels
	oldActive := Data.Streams.Active
	oldImages := Data.Cache.Images
	oldURLs := Data.Cache.StreamingURLS
	oldProto := System.ServerProtocol
	oldDomain := System.Domain
	t.Cleanup(func() {
		Settings.EpgSource = oldSource
		Data.XEPG.Channels = oldChannels
		Data.Streams.Active = oldActive
		Data.Cache.Images = oldImages
		Data.Cache.StreamingURLS = oldURLs
		System.ServerProtocol = oldProto
		System.Domain = oldDomain
	})

	System.ServerProtocol.XML = "http"
	System.ServerProtocol.M3U = "http"
	System.Domain = "localhost:34400"
	Data.Cache.StreamingURLS = make(map[string]StreamInfo)

	imgc, err := imgcache.New(t.TempDir(), "", false, NewHTTPClient())
	if err != nil {
		t.Fatalf("imgcache.New: %v", err)
	}
	Data.Cache.Images = imgc
}

func checkSanitizedM3U(t *testing.T, out string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if want := 1 + 2*len(hostileM3UValues); len(lines) != want {
		t.Fatalf("got %d lines, want %d:\n%s", len(lines), want, out)
	}
	for i := 1; i < len(lines); i += 2 {
		if !strings.HasPrefix(lines[i], "#EXTINF:") {
			t.Errorf("line %d: want #EXTINF line, got %q", i, lines[i])
		}
		if !strings.HasPrefix(lines[i+1], "http://localhost:34400/stream/") {
			t.Errorf("line %d: want stream URL, got %q", i+1, lines[i+1])
		}
	}
	if strings.ContainsRune(out, '\r') {
		t.Errorf("output contains CR:\n%q", out)
	}

	channels, err := m3u.MakeInterfaceFromM3U([]byte(out))
	if err != nil {
		t.Fatalf("MakeInterfaceFromM3U: %v", err)
	}
	if len(channels) != len(hostileM3UValues) {
		t.Fatalf("re-parsed %d channels, want %d:\n%s", len(channels), len(hostileM3UValues), out)
	}
	for i, c := range channels {
		stream := c.(map[string]string)
		want := hostileM3UValues[i]
		if stream["name"] != want.wantName {
			t.Errorf("channel %d name = %q, want %q", i, stream["name"], want.wantName)
		}
		if stream["tvg-name"] != want.wantName {
			t.Errorf("channel %d tvg-name = %q, want %q", i, stream["tvg-name"], want.wantName)
		}
		if stream["group-title"] != want.wantGroup {
			t.Errorf("channel %d group-title = %q, want %q", i, stream["group-title"], want.wantGroup)
		}
	}
}

func TestBuildM3UToWriter_SanitizesXEPG(t *testing.T) {
	setupM3USanitizeGlobals(t)
	Settings.EpgSource = "XEPG"
	Data.XEPG.Channels = make(map[string]XEPGChannelStruct, len(hostileM3UValues))
	for i, v := range hostileM3UValues {
		id := "x-ID." + string(rune('0'+i))
		Data.XEPG.Channels[id] = XEPGChannelStruct{
			XActive:     true,
			XEPG:        id,
			XChannelID:  string(rune('1' + i)),
			XName:       v.name,
			XGroupTitle: v.group,
			TvgID:       v.tvgID,
			TvgLogo:     v.logo,
			FileM3UID:   "M1",
			URL:         "http://upstream/" + id,
		}
	}

	var buf bytes.Buffer
	if err := buildM3UToWriter(&buf, nil, System.Domain); err != nil {
		t.Fatalf("buildM3UToWriter: %v", err)
	}
	checkSanitizedM3U(t, buf.String())
}

func TestBuildM3UToWriter_SanitizesPMS(t *testing.T) {
	setupM3USanitizeGlobals(t)
	Settings.EpgSource = "PMS"
	Data.Streams.Active = make([]any, 0, len(hostileM3UValues))
	for i, v := range hostileM3UValues {
		Data.Streams.Active = append(Data.Streams.Active, map[string]string{
			"name":         v.name,
			"group-title":  v.group,
			"tvg-id":       v.tvgID,
			"tvg-logo":     v.logo,
			"url":          "http://upstream/" + string(rune('a'+i)),
			"_file.m3u.id": "M1",
		})
	}

	var buf bytes.Buffer
	if err := buildM3UToWriter(&buf, nil, System.Domain); err != nil {
		t.Fatalf("buildM3UToWriter: %v", err)
	}
	checkSanitizedM3U(t, buf.String())
}
