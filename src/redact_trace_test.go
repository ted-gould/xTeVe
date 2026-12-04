package src

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Credentials embedded in the test URLs. None of these may reach a span.
const (
	traceSecretPassword = "hunter2pw"
	traceSecretToken    = "s3cr3ttoken"
)

// secretStreamURL points at a closed loopback port so requests fail fast.
var secretStreamURL = "http://alice:" + traceSecretPassword + "@127.0.0.1:1/live/stream.m3u8?token=" + traceSecretToken

// installRecordingTracer routes the global tracer provider to an in-memory
// exporter for the duration of the test.
func installRecordingTracer(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	orig := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(orig)
		_ = tp.Shutdown(context.Background())
	})
	return exporter
}

// spanAttributes collects every attribute of the spans named name, including
// those on span events (RecordError stores the message in an event).
func spanAttributes(spans tracetest.SpanStubs, name string) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	for _, s := range spans {
		if s.Name != name {
			continue
		}
		attrs = append(attrs, s.Attributes...)
		for _, ev := range s.Events {
			attrs = append(attrs, ev.Attributes...)
		}
	}
	return attrs
}

// assertNoSecrets fails if any span attribute or event attribute in the
// export contains a test credential.
func assertNoSecrets(t *testing.T, spans tracetest.SpanStubs) {
	t.Helper()
	for _, s := range spans {
		for _, kv := range spanAttributes(tracetest.SpanStubs{s}, s.Name) {
			v := kv.Value.String()
			if strings.Contains(v, traceSecretPassword) || strings.Contains(v, traceSecretToken) {
				t.Errorf("span %q attribute %s leaks a credential: %s", s.Name, kv.Key, v)
			}
		}
	}
}

// attributeValue returns the value of key on the spans named name.
func attributeValue(t *testing.T, spans tracetest.SpanStubs, name string, key attribute.Key) string {
	t.Helper()
	for _, kv := range spanAttributes(spans, name) {
		if kv.Key == key {
			return kv.Value.String()
		}
	}
	t.Fatalf("span %q has no attribute %s", name, key)
	return ""
}

func TestSpanAttributesRedactStreamURLs(t *testing.T) {
	exporter := installRecordingTracer(t)

	origRetry := Settings.StreamRetryEnabled
	Settings.StreamRetryEnabled = false
	t.Cleanup(func() { Settings.StreamRetryEnabled = origRetry })

	var tmpSegment = 1
	noop := func(error) {}

	stream := ThisStream{URL: secretStreamURL}
	_, err := processStreamingServerResponse(t.Context(), &stream, secretStreamURL, 0, "p", "/tmp/x/", &tmpSegment, noop, make([]byte, 1024), &BandwidthCalculation{})
	if err == nil {
		t.Fatal("expected a connection error from a closed port")
	}

	resp := &http.Response{ContentLength: maxPlaylistDownloadSize + 1, Body: http.NoBody}
	if err := stream.handleHLSStream(t.Context(), resp, 0, "p", "/tmp/x/", &tmpSegment, noop, secretStreamURL, &BandwidthCalculation{}); err == nil {
		t.Fatal("expected an error for an oversize playlist")
	}

	ctx, span := otel.Tracer("test").Start(t.Context(), "redirect")
	redirect, err := http.NewRequestWithContext(ctx, http.MethodGet, secretStreamURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewHTTPClient().CheckRedirect(redirect, []*http.Request{redirect}); err != nil {
		t.Fatal(err)
	}
	span.End()

	spans := exporter.GetSpans()
	assertNoSecrets(t, spans)

	want := "http://127.0.0.1:1/live/stream.m3u8?token=REDACTED"
	for _, c := range []struct {
		span string
		key  attribute.Key
	}{
		{"processStreamingServerResponse", "currentURL"},
		{"handleHLSStream", "currentURL"},
		{"redirect", "http.redirect.location"},
	} {
		if got := attributeValue(t, spans, c.span, c.key); got != want {
			t.Errorf("%s %s = %q, want %q", c.span, c.key, got, want)
		}
	}
}

func TestSpanRecordErrorRedactsWebDAVURLs(t *testing.T) {
	exporter := installRecordingTracer(t)

	if _, err := defaultFetchRemoteMetadata(t.Context(), secretStreamURL); err == nil {
		t.Fatal("expected an error fetching from a closed port")
	}

	spans := exporter.GetSpans()
	assertNoSecrets(t, spans)

	want := "http://127.0.0.1:1/live/stream.m3u8?token=REDACTED"
	if got := attributeValue(t, spans, "fetchRemoteMetadata", "http.url"); got != want {
		t.Errorf("http.url = %q, want %q", got, want)
	}
	if got := attributeValue(t, spans, "fetchRemoteMetadata", "exception.message"); !strings.Contains(got, want) {
		t.Errorf("exception.message = %q, want it to contain %q", got, want)
	}
	// otelhttp's own client span keeps url.full, redacted.
	if got := attributeValue(t, spans, "HTTP HEAD", urlFullKey); got != want {
		t.Errorf("otelhttp url.full = %q, want %q", got, want)
	}
}

func TestRedactURLAttributesLeavesInputUntouched(t *testing.T) {
	in := []attribute.KeyValue{attribute.String("other", secretStreamURL), urlFullKey.String(secretStreamURL)}
	out := redactURLAttributes(in)
	if got := out[1].Value.AsString(); strings.Contains(got, traceSecretToken) {
		t.Errorf("url.full not redacted: %s", got)
	}
	if out[0] != in[0] {
		t.Error("unrelated attribute changed")
	}
	if in[1].Value.AsString() != secretStreamURL {
		t.Error("input slice was modified")
	}
}

func TestRedactError(t *testing.T) {
	plain := errors.New("plain " + traceSecretToken)
	if got := redactError(plain); got != plain {
		t.Errorf("non-URL error changed: %v", got)
	}
	if redactError(nil) != nil {
		t.Error("nil error changed")
	}

	urlErr := &url.Error{Op: "Get", URL: secretStreamURL, Err: errors.New("connection refused")}

	direct := redactError(urlErr)
	var gotURLErr *url.Error
	if !errors.As(direct, &gotURLErr) {
		t.Fatalf("bare *url.Error lost its type: %T", direct)
	}
	if strings.Contains(direct.Error(), traceSecretToken) || strings.Contains(direct.Error(), traceSecretPassword) {
		t.Errorf("bare *url.Error not redacted: %v", direct)
	}
	if !errors.Is(gotURLErr.Err, urlErr.Err) {
		t.Error("bare *url.Error lost its cause")
	}

	wrapped := redactError(fmt.Errorf("open stream: %w", urlErr))
	want := `open stream: Get "http://127.0.0.1:1/live/stream.m3u8?token=REDACTED": connection refused`
	if wrapped.Error() != want {
		t.Errorf("wrapped error = %q, want %q", wrapped.Error(), want)
	}
}

func TestStreamConnectionErrorLogsRedactURL(t *testing.T) {
	origRetry, origMax, origDelay := Settings.StreamRetryEnabled, Settings.StreamMaxRetries, Settings.StreamRetryDelay
	Settings.StreamRetryEnabled, Settings.StreamMaxRetries, Settings.StreamRetryDelay = true, 1, 0
	t.Cleanup(func() {
		Settings.StreamRetryEnabled, Settings.StreamMaxRetries, Settings.StreamRetryDelay = origRetry, origMax, origDelay
	})

	var streamErrs []error
	var returned error
	logs := captureLogs(t, func() {
		var tmpSegment = 1
		stream := ThisStream{URL: secretStreamURL}
		_, returned = processStreamingServerResponse(t.Context(), &stream, secretStreamURL, 0, "p", "/tmp/x/", &tmpSegment,
			func(e error) { streamErrs = append(streamErrs, e) }, make([]byte, 1024), &BandwidthCalculation{})
	})

	if returned == nil || len(streamErrs) == 0 {
		t.Fatal("expected a connection error from a closed port")
	}
	if !strings.Contains(logs, "Stream Error") || !strings.Contains(logs, "[ERROR]") {
		t.Fatalf("expected retry and error log lines, got:\n%s", logs)
	}
	texts := append([]string{logs, returned.Error()}, streamErrs[0].Error())
	for _, s := range texts {
		if strings.Contains(s, traceSecretToken) || strings.Contains(s, traceSecretPassword) {
			t.Errorf("credential leaked: %s", s)
		}
	}
	if !strings.Contains(logs, "token=REDACTED") {
		t.Errorf("expected the redacted URL in the logs, got:\n%s", logs)
	}
}
