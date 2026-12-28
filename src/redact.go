package src

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// redactedURLPlaceholder is logged in place of a URL that could not be parsed.
const redactedURLPlaceholder = "[unparseable URL]"

// m3u8SummaryLines is the number of playlist lines included in debug summaries.
const m3u8SummaryLines = 8

// redactURL returns rawURL with userinfo and the fragment removed and every
// query parameter value replaced by REDACTED. Scheme, host and path are kept so
// the result is still useful in logs. Unparseable input yields a placeholder.
func redactURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return redactedURLPlaceholder
	}

	u.User = nil
	u.Fragment = ""
	u.RawFragment = ""
	u.RawQuery = redactQuery(u.RawQuery)
	u.ForceQuery = false

	// "//@//x" parses as an empty authority with path "//x". Once the
	// userinfo is dropped, String() would emit the path bare, and "//x"
	// reads back as an authority, so "//@//user:pass@h" would be logged as
	// "//user:pass@h". Keep the path unambiguous the way net/url does for
	// a colon in the first segment.
	if u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "//") {
		u.Path = "/." + u.Path
		u.RawPath = ""
	}

	return u.String()
}

// redactedError carries an error message with its URL redacted. It is used for
// errors that wrap a *url.Error, whose text would otherwise contain the raw URL.
type redactedError struct {
	msg string
}

func (e *redactedError) Error() string { return e.msg }

// redactError returns err with the URL of any *url.Error in its chain passed
// through redactURL, so it can be recorded on a span or logged. net/http
// client errors are *url.Error values whose message includes the full request
// URL. A bare *url.Error keeps its type; a wrapped one becomes a
// *redactedError with the same message, redacted. Other errors are returned
// unchanged.
func redactError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) || urlErr.URL == "" {
		return err
	}

	redacted := redactURL(urlErr.URL)
	if direct, ok := err.(*url.Error); ok {
		return &url.Error{Op: direct.Op, URL: redacted, Err: direct.Err}
	}

	return &redactedError{msg: strings.ReplaceAll(err.Error(), urlErr.URL, redacted)}
}

// redactQuery keeps the parameter names of a raw query string, in order, and
// replaces each value with REDACTED.
func redactQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}

	var b strings.Builder
	b.Grow(len(rawQuery))

	for part := range strings.SplitSeq(rawQuery, "&") {
		if part == "" {
			continue
		}
		key, _, _ := strings.Cut(part, "=")
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(key)
		b.WriteString("=REDACTED")
	}

	return b.String()
}

// redactM3U8Line redacts a single playlist line: URI lines are passed through
// redactURL and URI="..." attributes in tag lines have their value redacted.
func redactM3U8Line(line string) string {
	line = strings.TrimRight(line, "\r")
	if line == "" {
		return line
	}

	if !strings.HasPrefix(line, "#") {
		return redactURL(line)
	}

	const attr = `URI="`
	start := strings.Index(line, attr)
	if start == -1 {
		return line
	}
	valueStart := start + len(attr)
	end := strings.IndexByte(line[valueStart:], '"')
	if end == -1 {
		return line[:valueStart] + redactURL(line[valueStart:])
	}
	valueEnd := valueStart + end

	return line[:valueStart] + redactURL(line[valueStart:valueEnd]) + redactM3U8Line(line[valueEnd:])
}

// summarizeM3U8 describes a playlist body for debug logging without exposing
// tokenized URLs: byte length, segment count and the first few redacted lines.
func summarizeM3U8(body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "M3U8 Playlist:%d bytes, %d segments", len(body), strings.Count(body, "#EXTINF"))

	remainder := body
	for i := 0; i < m3u8SummaryLines && remainder != ""; i++ {
		var line string
		line, remainder, _ = strings.Cut(remainder, "\n")
		b.WriteByte('\n')
		b.WriteString(redactM3U8Line(line))
	}
	if remainder != "" {
		b.WriteString("\n...")
	}

	return b.String()
}
