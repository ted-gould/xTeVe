package src

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// defaultResponseHeaderTimeout bounds how long we wait for an upstream server
// to send response headers after the request was written. Upstream servers are
// untrusted; without this a server that accepts the connection and never
// answers would hold the caller (and its tuner slot) forever.
const defaultResponseHeaderTimeout = 15 * time.Second

// responseHeaderTimeout is read when a transport is built (see newXTeVeTransport).
// Tests may override it and build a fresh transport.
var responseHeaderTimeout = defaultResponseHeaderTimeout

var (
	xTeVeTransport *http.Transport
	transportOnce  sync.Once
)

// getXTeVeTransport returns the shared transport, built once.
func getXTeVeTransport() *http.Transport {
	transportOnce.Do(func() {
		xTeVeTransport = newXTeVeTransport()
	})
	return xTeVeTransport
}

// errSSRFBlocked marks dial rejections from the SSRF guard so they are not retried.
var errSSRFBlocked = errors.New("SSRF protection")

// Shared-address space used for carrier-grade NAT (RFC 6598).
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// blockedIPReason reports why a dial to ip must be refused, or "" when it is
// allowed. Loopback, link-local and unspecified addresses are refused unless
// allowLoopback is set. With blockPrivate, RFC1918, CGNAT 100.64.0.0/10 and
// IPv6 ULA fc00::/7 are refused as well. IPv4-mapped IPv6 addresses are
// checked as their IPv4 form.
func blockedIPReason(ip netip.Addr, allowLoopback, blockPrivate bool) string {
	ip = ip.Unmap()
	if !allowLoopback {
		switch {
		case ip.IsLoopback():
			return "loopback"
		case ip.IsLinkLocalUnicast():
			return "link-local"
		case ip.IsUnspecified():
			return "unspecified"
		}
	}
	if blockPrivate && (ip.IsPrivate() || cgnatPrefix.Contains(ip)) {
		return "private network"
	}
	return ""
}

type trustedHostKey struct{}

// withTrustedURL marks the host:port of a URL the user configured directly
// (provider playlists, XMLTV files, HDHomeRun tuners) as exempt from the
// BlockPrivateNetworks rule for requests made with the returned context.
// Redirects to any other host are still checked.
func withTrustedURL(ctx context.Context, rawURL string) context.Context {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return ctx
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	return context.WithValue(ctx, trustedHostKey{}, net.JoinHostPort(u.Hostname(), port))
}

type blockPrivateKey struct{}

// ssrfPolicyTransport snapshots Settings.BlockPrivateNetworks into the request
// context on the caller's goroutine. The dialer runs on a transport goroutine
// that can outlive the request, so it reads the snapshot instead of Settings.
// Every redirect hop passes through RoundTrip again.
type ssrfPolicyTransport struct {
	next http.RoundTripper
}

func (t ssrfPolicyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := context.WithValue(req.Context(), blockPrivateKey{}, Settings.BlockPrivateNetworks)
	return t.next.RoundTrip(req.WithContext(ctx))
}

// shouldBlockPrivate reports whether the private-network rule applies to a
// dial to addr. Without a snapshot it falls back to the current setting.
func shouldBlockPrivate(ctx context.Context, addr string) bool {
	block, ok := ctx.Value(blockPrivateKey{}).(bool)
	if !ok {
		block = Settings.BlockPrivateNetworks
	}
	return block && !isTrustedDial(ctx, addr)
}

func isTrustedDial(ctx context.Context, addr string) bool {
	trusted, ok := ctx.Value(trustedHostKey{}).(string)
	return ok && strings.EqualFold(trusted, addr)
}

func loopbackAllowed() bool {
	v := os.Getenv("XTEVE_ALLOW_LOOPBACK")
	return v == "true" || v == "1"
}

// ssrfControl returns a dialer Control hook that checks the resolved IP right
// before connecting, so DNS rebinding and redirects are covered.
func ssrfControl(allowLoopback, blockPrivate bool) func(string, string, syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return nil
		}
		if reason := blockedIPReason(ip, allowLoopback, blockPrivate); reason != "" {
			return fmt.Errorf("%w: access to %s %s denied", errSSRFBlocked, reason, host)
		}
		return nil
	}
}

// newXTeVeTransport builds a new transport using the current timeout settings.
func newXTeVeTransport() *http.Transport {
	var t *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	} else {
		t = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}
	t.DialContext = dialContextWithRetry
	t.ResponseHeaderTimeout = responseHeaderTimeout
	return t
}

// idleTimeoutReader aborts reads that receive no data for too long.
type idleTimeoutReader struct {
	rc      io.ReadCloser
	timeout time.Duration
	timer   *time.Timer
	fired   atomic.Bool
	errIdle error
}

// newIdleTimeoutReader wraps rc so that a single Read blocking longer than
// timeout closes rc (unblocking the Read) and returns errIdle. The timer only
// runs while a Read is in progress, so time spent processing between reads is
// not counted.
func newIdleTimeoutReader(rc io.ReadCloser, timeout time.Duration, errIdle error) *idleTimeoutReader {
	r := &idleTimeoutReader{rc: rc, timeout: timeout, errIdle: errIdle}
	r.timer = time.AfterFunc(timeout, func() {
		r.fired.Store(true)
		rc.Close()
	})
	r.timer.Stop()
	return r
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	if r.fired.Load() {
		return 0, r.errIdle
	}
	r.timer.Reset(r.timeout)
	n, err := r.rc.Read(p)
	if !r.timer.Stop() && r.fired.Load() {
		return n, r.errIdle
	}
	return n, err
}

func (r *idleTimeoutReader) Close() error {
	r.timer.Stop()
	return r.rc.Close()
}

func dialContextWithRetry(ctx context.Context, network, addr string) (net.Conn, error) {
	var conn net.Conn
	var err error

	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	allowLoopback := loopbackAllowed()
	blockPrivate := shouldBlockPrivate(ctx, addr)
	if !allowLoopback || blockPrivate {
		dialer.Control = ssrfControl(allowLoopback, blockPrivate)
	}

	// Retry loop for transient errors (like DNS "server misbehaving")
	for i := 0; i < 3; i++ {
		conn, err = dialer.DialContext(ctx, network, addr)
		if err == nil {
			return conn, nil
		}
		if errors.Is(err, errSSRFBlocked) {
			return nil, err
		}

		// Wait before retry
		if i < 2 {
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
	}
	return nil, err
}

// NewHTTPClient returns a new http.Client with cookiejar and redirect limits
func NewHTTPClient() *http.Client {
	return newHTTPClientWithTransport(getXTeVeTransport())
}

// newHTTPClientWithTransport builds a client like NewHTTPClient on top of the
// given transport. Tests use it with a freshly built transport.
func newHTTPClientWithTransport(transport *http.Transport) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar:       jar,
		Transport: otelhttp.NewTransport(ssrfPolicyTransport{next: transport}, otelhttp.WithTracerProvider(redactingTracerProvider{})),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}

			// Add attributes and event to the current span if it exists.
			// req.Context() inherits the context from the original request.
			span := trace.SpanFromContext(req.Context())
			if span.IsRecording() {
				// Record the number of redirects encountered so far.
				// via contains the requests that have already been made.
				span.SetAttributes(attribute.Int("http.redirect_count", len(via)))

				// Record the redirect event with the target location.
				span.AddEvent("http.redirect", trace.WithAttributes(
					attribute.String("http.redirect.location", redactURL(req.URL.String())),
				))
			}

			return nil
		},
	}
}

// isResponseHeaderTimeout reports whether err is a net/http ResponseHeaderTimeout.
// otelhttp records all *url.Error values under the same error type, so we detect
// this specifically and add a custom span attribute to keep it queryable in traces.
func isResponseHeaderTimeout(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr) && strings.Contains(urlErr.Error(), "timeout awaiting response headers")
}

func ConnectWithRetry(client *http.Client, req *http.Request) (*http.Response, error) {
	var resp *http.Response
	var err error
	var retries = 0

	for {
		resp, err = client.Do(req)

		if err != nil {
			if resp != nil {
				debugResponse(resp)
			}
			if isResponseHeaderTimeout(err) {
				span := trace.SpanFromContext(req.Context())
				span.SetAttributes(attribute.Bool("stream.response_header_timeout", true))
				span.RecordError(redactError(err))
			}
			if Settings.StreamRetryEnabled && retries < Settings.StreamMaxRetries {
				retries++
				showInfo(fmt.Sprintf("Stream Error (%s). Retry %d/%d in %d milliseconds.", redactError(err).Error(), retries, Settings.StreamMaxRetries, Settings.StreamRetryDelay))
				time.Sleep(time.Duration(Settings.StreamRetryDelay) * time.Millisecond)
				continue
			}
			return nil, err
		}

		// 206 is a valid answer when the caller sent a Range header (stream resume).
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			if Settings.StreamRetryEnabled && retries < Settings.StreamMaxRetries {
				// Release the connection of the failed attempt before retrying.
				resp.Body.Close()
				retries++
				showInfo(fmt.Sprintf("Stream HTTP Status Error (%s). Retry %d/%d in %d milliseconds.", http.StatusText(resp.StatusCode), retries, Settings.StreamMaxRetries, Settings.StreamRetryDelay))
				time.Sleep(time.Duration(Settings.StreamRetryDelay) * time.Millisecond)
				continue
			}
			return resp, fmt.Errorf("bad status: %s", resp.Status)
		}

		return resp, nil
	}
}
