package src

// Fuzz targets for the parsers that read untrusted upstream data (HLS
// playlists, HTTP headers, gzip bodies) and for the helpers that must keep
// secrets out of logs. Each target asserts the rules in AGENTS.md
// ("Untrusted Upstream Data") as properties, not just "does not panic".
//
// The seed corpus runs with every `go test`. To fuzz one target:
//
//	go test ./src -run '^$' -fuzz '^FuzzParseM3U8$' -fuzztime 60s

import (
	"bytes"
	"compress/gzip"
	"math"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode"
)

// fuzzSecret is planted in places a redactor must remove. Inputs that already
// contain it are skipped so a hit always means a leak.
const fuzzSecret = "S3cr3tT0k3n"

var m3u8Seeds = []string{
	"#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:7\n#EXTINF:10.0,\nseg1.ts\n#EXTINF:9.5,\n/abs/seg2.ts\n#EXTINF:4,\nhttp://cdn.example/seg3.ts?token=abc\n#EXT-X-ENDLIST\n",
	"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1280000,RESOLUTION=640x360\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2560000\nhttps://cdn.example/high.m3u8\n",
	"#EXTM3U\r\n#EXT-X-PLAYLIST-TYPE:VOD\r\n#EXTINF:5,\r\nseg.ts\r\n",
	"#EXTM3U\n#EXTINF:NaN,\nseg.ts\n",
	"#EXTM3U\n#EXTINF:1e308,\nseg.ts\n#EXTINF:-1,\nseg.ts\n",
	"#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:9223372036854775807\n#EXTINF:1,\na.ts\n#EXTINF:1,\nb.ts\n",
	"#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=-5\nx.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=99999999999999999999\ny.m3u8\n",
	"#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"https://k.example/key?token=abc\"\n#EXTINF:2,\n//proto-relative/seg.ts\n",
	"not a playlist",
}

// FuzzParseM3U8 feeds arbitrary playlist bodies to ParseM3U8 and checks that
// every accepted segment has a sane duration, that variant bandwidths are
// positive and that the pacing wait at the end stays bounded.
func FuzzParseM3U8(f *testing.F) {
	for _, s := range m3u8Seeds {
		f.Add(s, false, int64(0))
		f.Add(s, true, int64(5))
	}

	initBufferVFS(true)
	origPoll := hlsPlaylistPollInterval
	hlsPlaylistPollInterval = 0
	f.Cleanup(func() { hlsPlaylistPollInterval = origPoll })

	f.Fuzz(func(t *testing.T, body string, status bool, lastSequence int64) {
		stream := ThisStream{
			Body:               body,
			Status:             status,
			LastSequence:       lastSequence,
			M3U8URL:            "http://origin.example/live/index.m3u8",
			URLStreamingServer: "http://origin.example",
			Folder:             "/fuzz/no-such-folder/",
		}

		start := time.Now()
		err := ParseM3U8(&stream)
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("ParseM3U8 took %s; playlist values must not drive unbounded waits", elapsed)
		}
		if err != nil {
			return
		}

		for i, seg := range stream.Segment {
			if math.IsNaN(seg.Duration) || math.IsInf(seg.Duration, 0) || seg.Duration < 0 || seg.Duration > maxHLSSegmentDuration {
				t.Errorf("segment %d has invalid duration %v", i, seg.Duration)
			}
			if seg.URL == "" {
				t.Errorf("segment %d has an empty URL", i)
			}
		}
		for bw, ds := range stream.DynamicStream {
			if bw <= 0 || ds.Bandwidth != bw {
				t.Errorf("variant stored under bandwidth %d has bandwidth %d", bw, ds.Bandwidth)
			}
		}
	})
}

// FuzzParseSegmentDuration checks that #EXTINF durations are never NaN,
// infinite, negative or above maxHLSSegmentDuration.
func FuzzParseSegmentDuration(f *testing.F) {
	for _, s := range []string{"10", "9.5", "NaN", "nan", "Inf", "-Inf", "+Inf", "-0", "1e308", "-1", "0x1p-2", "1_0", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, value string) {
		d, err := parseSegmentDuration(value)
		if err != nil {
			return
		}
		if math.IsNaN(d) || math.IsInf(d, 0) || d < 0 || d > maxHLSSegmentDuration {
			t.Fatalf("parseSegmentDuration(%q) = %v", value, d)
		}
	})
}

// FuzzGetM3U8Bandwidth checks the BANDWIDTH attribute parser on arbitrary
// #EXT-X-STREAM-INF lines.
func FuzzGetM3U8Bandwidth(f *testing.F) {
	for _, s := range []string{"BANDWIDTH=1280000,RESOLUTION=1x1", "BANDWIDTH=", "BANDWIDTH=-1", "AVERAGE-BANDWIDTH=5,BANDWIDTH=6", "BANDWIDTH=99999999999999999999999"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		_ = getM3U8Bandwidth(line)
	})
}

// FuzzRedactURL checks that redactURL removes userinfo, fragments and every
// query value from arbitrary input, and never echoes a planted credential.
func FuzzRedactURL(f *testing.F) {
	for _, s := range []string{
		"http://user:pass@host:8080/path/file.m3u8?token=abc&x=1#frag",
		"https://host/p?;a=b&&c",
		"//host/p?x=y",
		"mailto:foo?tok=1",
		"rtmp://h/app/stream?auth=1",
		"http://[::1]:80/?a=%zz",
		"http://%zz/",
		"/relative/path?k=v",
		"",
	} {
		f.Add(s, "/p")
	}

	f.Fuzz(func(t *testing.T, raw, path string) {
		out := redactURL(raw)
		if _, err := url.Parse(raw); err != nil {
			if out != redactedURLPlaceholder && raw != "" {
				t.Fatalf("redactURL(%q) = %q, want placeholder", raw, out)
			}
		} else if u, err := url.Parse(out); err == nil {
			checkRedactedURL(t, raw, u)
		}

		// A credential placed in the userinfo and in a query value must not survive.
		u := &url.URL{Scheme: "http", Host: "h.example", Path: path}
		clean := u.String()
		if strings.Contains(clean, fuzzSecret) || strings.Contains(path, fuzzSecret) {
			return
		}
		u.User = url.UserPassword("user", fuzzSecret)
		u.RawQuery = "token=" + url.QueryEscape(fuzzSecret)
		if got := redactURL(u.String()); strings.Contains(got, fuzzSecret) {
			t.Fatalf("redactURL leaked the credential: %q -> %q", u.String(), got)
		}
	})
}

func checkRedactedURL(t *testing.T, raw string, u *url.URL) {
	t.Helper()
	if u.User != nil {
		t.Errorf("redactURL(%q) kept userinfo: %q", raw, u.String())
	}
	if u.Fragment != "" {
		t.Errorf("redactURL(%q) kept fragment: %q", raw, u.String())
	}
	for part := range strings.SplitSeq(u.RawQuery, "&") {
		if part == "" {
			continue
		}
		if _, value, _ := strings.Cut(part, "="); value != "REDACTED" {
			t.Errorf("redactURL(%q) kept query value %q", raw, value)
		}
	}
}

// FuzzSummarizeM3U8 plants a credential in the query string of every URI line
// and URI="..." attribute of an arbitrary playlist and checks that the debug
// summary never contains it.
func FuzzSummarizeM3U8(f *testing.F) {
	for _, s := range m3u8Seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if strings.Contains(body, fuzzSecret) {
			return
		}
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			trimmed := strings.TrimRight(line, "\r")
			switch {
			case trimmed == "":
			case strings.HasPrefix(trimmed, "#"):
				lines[i] = strings.ReplaceAll(line, `URI="`, `URI="http://k.example/?tok=`+fuzzSecret+"&x=")
			default:
				lines[i] = trimmed + "?tok=" + fuzzSecret
			}
		}
		planted := strings.Join(lines, "\n")
		if got := summarizeM3U8(planted); strings.Contains(got, fuzzSecret) {
			t.Fatalf("summarizeM3U8 leaked the credential:\ninput: %q\nsummary: %q", planted, got)
		}
	})
}

// FuzzContentDispositionFilename checks that a server-supplied filename is
// always reduced to a plain base name.
func FuzzContentDispositionFilename(f *testing.F) {
	for _, s := range []string{
		`attachment; filename="list.m3u"`,
		"attachment; filename",
		`attachment; filename="../../etc/passwd"`,
		`attachment; filename="..\\..\\x.m3u"`,
		`attachment; filename*=UTF-8''%2e%2e%2fx.m3u`,
		`attachment; filename=".."`,
		`attachment; filename="a/"`,
		`inline; filename=" "`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, header string) {
		checkSafeFilename(t, contentDispositionFilename(header), true)
	})
}

// checkSafeFilename fails if name could escape the folder it is joined to.
func checkSafeFilename(t *testing.T, name string, allowEmpty bool) {
	t.Helper()
	if name == "" && allowEmpty {
		return
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) {
		t.Fatalf("unsafe filename %q", name)
	}
}

// FuzzSanitizeM3UValue checks that a sanitized value cannot break out of an
// #EXTINF attribute or start a new playlist line.
func FuzzSanitizeM3UValue(f *testing.F) {
	for _, s := range []string{"plain", "a\"b", "x\r\n#EXTINF:-1,evil\nhttp://evil", " "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := sanitizeM3UValue(s)
		if strings.ContainsAny(out, "\r\n\"") {
			t.Fatalf("sanitizeM3UValue(%q) = %q", s, out)
		}
		if len(out) != len(s) {
			t.Fatalf("sanitizeM3UValue changed the length: %q -> %q", s, out)
		}
	})
}

// FuzzExtractGZIP checks the decompression limit on arbitrary bodies, both as
// given and wrapped in a valid gzip stream.
func FuzzExtractGZIP(f *testing.F) {
	f.Add([]byte("#EXTM3U\n"), false)
	f.Add(bytes.Repeat([]byte("A"), 5000), true)
	f.Add([]byte{0x1f, 0x8b, 0x08, 0x00}, false)

	origLimit := maxProviderDownloadSize
	maxProviderDownloadSize = 4096
	f.Cleanup(func() { maxProviderDownloadSize = origLimit })

	f.Fuzz(func(t *testing.T, data []byte, wrap bool) {
		input := data
		if wrap {
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			_, _ = zw.Write(data)
			_ = zw.Close()
			input = buf.Bytes()
		}

		body, err := extractGZIP(input, "fuzz.gz")
		if err != nil {
			if !wrap || int64(len(data)) <= maxProviderDownloadSize {
				t.Fatalf("unexpected error: %v", err)
			}
			return
		}
		if wrap {
			if int64(len(data)) > maxProviderDownloadSize {
				t.Fatalf("accepted %d decompressed bytes, limit is %d", len(data), maxProviderDownloadSize)
			}
			if !bytes.Equal(body, data) {
				t.Fatalf("decompressed body differs from input")
			}
		}
	})
}

// FuzzBlockedIPReason checks the SSRF guard against an independent oracle
// built on the net package, and that IPv4-mapped IPv6 addresses get the same
// verdict as their IPv4 form.
func FuzzBlockedIPReason(f *testing.F) {
	for _, s := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1", "169.254.169.254", "fe80::1", "0.0.0.0", "::", "10.0.0.1", "100.64.0.1", "fd00::1", "8.8.8.8", "::ffff:10.1.2.3"} {
		a := netip.MustParseAddr(s).As16()
		f.Add(a[:], false, false)
		f.Add(a[:], false, true)
	}
	f.Fuzz(func(t *testing.T, raw []byte, allowLoopback, blockPrivate bool) {
		if len(raw) != 16 && len(raw) != 4 {
			return
		}
		ip, _ := netip.AddrFromSlice(raw)
		got := blockedIPReason(ip, allowLoopback, blockPrivate) != ""

		std := net.IP(raw)
		want := false
		if !allowLoopback && (std.IsLoopback() || std.IsLinkLocalUnicast() || std.IsUnspecified()) {
			want = true
		}
		if blockPrivate && (std.IsPrivate() || cgnatPrefix.Contains(ip.Unmap())) {
			want = true
		}
		if got != want {
			t.Fatalf("blockedIPReason(%s, allowLoopback=%v, blockPrivate=%v) blocked=%v, oracle says %v", ip, allowLoopback, blockPrivate, got, want)
		}

		if ip.Is4() {
			mapped := netip.AddrFrom16(ip.As16())
			if (blockedIPReason(mapped, allowLoopback, blockPrivate) != "") != got {
				t.Fatalf("%s and %s get different verdicts", ip, mapped)
			}
		}
	})
}
