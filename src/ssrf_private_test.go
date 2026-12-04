package src

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// unroutablePrivateURL points at an RFC1918 address. The tests never need it
// to be reachable: with the setting on, the dialer's Control hook rejects it
// before any packet is sent; with it off, only the error type is checked.
const unroutablePrivateURL = "http://10.255.255.1:9/"

func setBlockPrivateNetworks(t *testing.T, on bool) {
	t.Helper()
	old := Settings.BlockPrivateNetworks
	Settings.BlockPrivateNetworks = on
	t.Cleanup(func() { Settings.BlockPrivateNetworks = old })
}

func isSSRFError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SSRF protection")
}

func TestBlockedIPReason(t *testing.T) {
	tests := []struct {
		ip           string
		allowLoop    bool
		blockPrivate bool
		blocked      bool
	}{
		// Existing loopback / link-local / unspecified rules.
		{"127.0.0.1", false, false, true},
		{"::1", false, false, true},
		{"::ffff:127.0.0.1", false, false, true},
		{"169.254.169.254", false, false, true},
		{"fe80::1", false, false, true},
		{"0.0.0.0", false, false, true},
		{"::", false, false, true},
		{"127.0.0.1", true, false, false},
		{"169.254.169.254", true, true, false},

		// Private ranges are allowed while the setting is off.
		{"10.0.0.1", false, false, false},
		{"192.168.1.1", false, false, false},
		{"100.64.0.1", false, false, false},
		{"fd00::1", false, false, false},

		// Private ranges are blocked while the setting is on.
		{"10.0.0.1", false, true, true},
		{"10.255.255.255", false, true, true},
		{"172.16.0.1", false, true, true},
		{"172.31.255.255", false, true, true},
		{"192.168.1.1", false, true, true},
		{"100.64.0.1", false, true, true},
		{"100.127.255.255", false, true, true},
		{"fc00::1", false, true, true},
		{"fd12:3456:789a::1", false, true, true},
		{"::ffff:192.168.1.1", false, true, true},
		{"::ffff:10.1.2.3", false, true, true},
		{"::ffff:100.64.1.1", false, true, true},
		// Private ranges stay blocked even if loopback is explicitly allowed.
		{"192.168.1.1", true, true, true},

		// Boundaries and public addresses are never blocked by the rule.
		{"172.15.255.255", false, true, false},
		{"172.32.0.1", false, true, false},
		{"100.63.255.255", false, true, false},
		{"100.128.0.1", false, true, false},
		{"192.169.0.1", false, true, false},
		{"8.8.8.8", false, true, false},
		{"1.1.1.1", false, true, false},
		{"2001:4860:4860::8888", false, true, false},
		{"fe00::1", false, true, false},
		{"::ffff:8.8.8.8", false, true, false},
	}

	for _, tt := range tests {
		ip := netip.MustParseAddr(tt.ip)
		reason := blockedIPReason(ip, tt.allowLoop, tt.blockPrivate)
		if got := reason != ""; got != tt.blocked {
			t.Errorf("blockedIPReason(%s, allowLoopback=%v, blockPrivate=%v) = %q, want blocked=%v",
				tt.ip, tt.allowLoop, tt.blockPrivate, reason, tt.blocked)
		}
	}
}

func dialPrivate(t *testing.T, ctx context.Context) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, unroutablePrivateURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := NewHTTPClient().Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	return err
}

func TestNewHTTPClient_BlockPrivateNetworks(t *testing.T) {
	t.Run("setting on blocks private IP", func(t *testing.T) {
		setBlockPrivateNetworks(t, true)
		start := time.Now()
		err := dialPrivate(t, t.Context())
		if !isSSRFError(err) {
			t.Fatalf("expected SSRF protection error, got: %v", err)
		}
		// Rejected in Control before connecting, so no timeout is involved.
		if d := time.Since(start); d > 250*time.Millisecond {
			t.Errorf("rejection took %v; expected it before any connect attempt", d)
		}
	})

	t.Run("setting off does not apply the rule", func(t *testing.T) {
		setBlockPrivateNetworks(t, false)
		if err := dialPrivate(t, t.Context()); isSSRFError(err) {
			t.Fatalf("private IP must not be SSRF-blocked with the setting off, got: %v", err)
		}
	})

	t.Run("user-configured host is exempt", func(t *testing.T) {
		setBlockPrivateNetworks(t, true)
		ctx := withTrustedURL(t.Context(), unroutablePrivateURL)
		if err := dialPrivate(t, ctx); isSSRFError(err) {
			t.Fatalf("user-configured host must be exempt from the private-network rule, got: %v", err)
		}
	})
}

// TestDownloadFileFromServer_PrivateExemption checks that provider downloads
// (user-configured M3U/XMLTV/HDHomeRun URLs) are exempt, but a redirect from
// that host to a different private host is still blocked.
func TestDownloadFileFromServer_PrivateExemption(t *testing.T) {
	setBlockPrivateNetworks(t, true)
	t.Setenv("XTEVE_ALLOW_LOOPBACK", "true")

	t.Run("configured private URL is exempt", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		_, _, err := downloadFileFromServer(ctx, unroutablePrivateURL+"lineup.json")
		if isSSRFError(err) {
			t.Fatalf("configured provider URL must be exempt, got: %v", err)
		}
	})

	t.Run("redirect to other private host is blocked", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, unroutablePrivateURL+"admin", http.StatusFound)
		}))
		defer ts.Close()

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _, err := downloadFileFromServer(ctx, ts.URL+"/playlist.m3u")
		if !isSSRFError(err) {
			t.Fatalf("redirect to a different private host must be blocked, got: %v", err)
		}
	})
}
