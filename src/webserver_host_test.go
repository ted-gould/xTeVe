package src

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const configuredDomain = "configured.example:34400"

// setupHostTest sets the configured address and restores global state after.
func setupHostTest(t *testing.T) {
	t.Helper()
	originalDomain := System.Domain
	originalProtocol := System.ServerProtocol
	originalAuthWeb := Settings.AuthenticationWEB
	originalWizard := System.ConfigurationWizard
	originalImagesUpload := System.Folder.ImagesUpload
	t.Cleanup(func() {
		System.Domain = originalDomain
		System.ServerProtocol = originalProtocol
		Settings.AuthenticationWEB = originalAuthWeb
		System.ConfigurationWizard = originalWizard
		System.Folder.ImagesUpload = originalImagesUpload
	})
	System.Domain = configuredDomain
	System.ServerProtocol.WEB = "http"
	System.ServerProtocol.DVR = "http"
	System.ServerProtocol.M3U = "http"
	System.ServerProtocol.XML = "http"
	Settings.AuthenticationWEB = false
	System.ConfigurationWizard = false
	System.Folder.ImagesUpload = t.TempDir() + string(os.PathSeparator)
}

// discoverBaseURL requests /discover.json with the given Host header and
// returns the BaseURL the server advertises to that client.
func discoverBaseURL(t *testing.T, handler http.Handler, host string) string {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/discover.json", nil)
	req.Host = host
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("discover.json returned %d", rr.Code)
	}
	var discover struct {
		BaseURL   string `json:"BaseURL"`
		LineupURL string `json:"LineupURL"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &discover); err != nil {
		t.Fatalf("bad discover.json: %v\n%s", err, rr.Body.String())
	}
	if !strings.HasPrefix(discover.LineupURL, discover.BaseURL+"/") {
		t.Errorf("LineupURL %q does not use BaseURL %q", discover.LineupURL, discover.BaseURL)
	}
	return discover.BaseURL
}

// TestRequestHostIsValidated verifies each response uses the client's own
// Host only when it is a well-formed host[:port], and the configured address
// otherwise.
func TestRequestHostIsValidated(t *testing.T) {
	setupHostTest(t)
	handler := newHTTPHandler()

	valid := []string{
		"localhost",
		"xteve-box",
		"tv.example.com",
		"tv.example.com:34400",
		"192.168.1.5:34400",
		"[::1]:34400",
		"[fe80::1]",
	}
	for _, host := range valid {
		if got := discoverBaseURL(t, handler, host); got != "http://"+host {
			t.Errorf("Host %q: BaseURL = %q, want the client's own host", host, got)
		}
	}

	invalid := []string{
		"",
		"evil.example/path",
		"evil.example:99999",
		"evil.example:abc",
		"user@evil.example",
		"<b>evil</b>",
		"evil example",
		"-evil.example",
		"evil..example",
		"::1:34400",
		"evil.example:34400:1",
		strings.Repeat("a", 64) + ".example",
	}
	for _, host := range invalid {
		if got := discoverBaseURL(t, handler, host); got != "http://"+configuredDomain {
			t.Errorf("Host %q: BaseURL = %q, want the configured address", host, got)
		}
	}
}

// TestHostHeaderDoesNotChangeSharedState verifies a request's Host header
// only affects the response to that request, never the address xTeVe gives
// other clients or uses for stored files.
func TestHostHeaderDoesNotChangeSharedState(t *testing.T) {
	setupHostTest(t)
	handler := newHTTPHandler()
	const attacker = "attacker.example:1"

	for _, path := range []string{"/", "/discover.json", "/web/", "/m3u/xteve.m3u", "/xmltv/xteve.xml", "/api/"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Host = attacker
		handler.ServeHTTP(httptest.NewRecorder(), req)
		if System.Domain != configuredDomain {
			t.Fatalf("request to %s with Host %q changed System.Domain to %q", path, attacker, System.Domain)
		}
	}

	// Another client is unaffected.
	if got := discoverBaseURL(t, handler, "tv.example.com:34400"); got != "http://tv.example.com:34400" {
		t.Errorf("BaseURL for a later client = %q", got)
	}
}

// TestWebSocketUsesRequestHost verifies the web UI shows addresses for the
// host the browser used, without changing shared state.
func TestWebSocketUsesRequestHost(t *testing.T) {
	setupHostTest(t)
	Settings.EpgSource = "XEPG"
	server := httptest.NewServer(newHTTPHandler())
	t.Cleanup(server.Close)

	const host = "tv.example.com:34400"
	u := "ws" + strings.TrimPrefix(server.URL, "http") + "/data/"
	conn, _, err := websocket.DefaultDialer.Dial(u, http.Header{"Host": {host}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	if err := conn.WriteJSON(map[string]string{"cmd": "getServerConfig"}); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var response struct {
		ClientInfo struct {
			DVR string `json:"DVR"`
			M3U string `json:"m3u-url"`
			XML string `json:"xepg-url"`
		} `json:"clientInfo"`
	}
	if err := conn.ReadJSON(&response); err != nil {
		t.Fatal(err)
	}

	if response.ClientInfo.DVR != host {
		t.Errorf("DVR = %q, want %q", response.ClientInfo.DVR, host)
	}
	if !strings.HasPrefix(response.ClientInfo.M3U, "http://"+host+"/m3u/xteve.m3u") {
		t.Errorf("M3U URL = %q", response.ClientInfo.M3U)
	}
	if response.ClientInfo.XML != "http://"+host+"/xmltv/xteve.xml" {
		t.Errorf("XMLTV URL = %q", response.ClientInfo.XML)
	}
	if System.Domain != configuredDomain {
		t.Errorf("WebSocket request changed System.Domain to %q", System.Domain)
	}
}

// TestStoredM3UUsesConfiguredDomain verifies the M3U file written to disk,
// which is shared by all clients, uses the configured address.
func TestStoredM3UUsesConfiguredDomain(t *testing.T) {
	setupHostTest(t)
	originalM3U, originalURLs := System.File.M3U, System.File.URLS
	t.Cleanup(func() { System.File.M3U, System.File.URLS = originalM3U, originalURLs })
	dir := t.TempDir()
	System.File.M3U = filepath.Join(dir, "xteve.m3u")
	System.File.URLS = filepath.Join(dir, "urls.json")

	// A request from a client with another Host must not leak into it.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/discover.json", nil)
	req.Host = "attacker.example:1"
	newHTTPHandler().ServeHTTP(httptest.NewRecorder(), req)

	if err := createM3UFile(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(System.File.M3U)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "http://"+configuredDomain+"/xmltv/xteve.xml") {
		t.Errorf("stored M3U does not use the configured address:\n%s", content)
	}
	if strings.Contains(string(content), "attacker.example") {
		t.Errorf("stored M3U uses a client's Host header:\n%s", content)
	}
}
