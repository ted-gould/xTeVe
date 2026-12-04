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

	"xteve/src/internal/authentication"

	"github.com/gorilla/websocket"
)

// setupWebAuth enables web authentication with one user and returns a valid
// session token for them. webAccess sets the user's "authentication.web" right.
func setupWebAuth(t *testing.T, webAccess bool) (token string) {
	t.Helper()

	tempDir, err := os.MkdirTemp("", "xteve_ws_auth")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tempDir) })

	originalConfig := System.Folder.Config
	originalImagesUpload := System.Folder.ImagesUpload
	originalAuthWeb := Settings.AuthenticationWEB
	originalWizard := System.ConfigurationWizard
	t.Cleanup(func() {
		System.Folder.Config = originalConfig
		System.Folder.ImagesUpload = originalImagesUpload
		Settings.AuthenticationWEB = originalAuthWeb
		System.ConfigurationWizard = originalWizard
	})

	System.Folder.Config = tempDir + string(os.PathSeparator)
	System.Folder.ImagesUpload = filepath.Join(tempDir, "images") + string(os.PathSeparator)
	Settings.AuthenticationWEB = true
	System.ConfigurationWizard = false

	if err := authentication.Init(filepath.Join(tempDir, "authentication.json"), 60); err != nil {
		t.Fatal(err)
	}
	if err := authentication.CreateDefaultUser("admin", "secret"); err != nil {
		t.Fatal(err)
	}
	token, err = authentication.UserAuthentication("admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	userID, err := authentication.GetUserID(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := authentication.WriteUserData(userID, map[string]any{"authentication.web": webAccess}); err != nil {
		t.Fatal(err)
	}
	return token
}

// dialWS opens the UI WebSocket, sending header with the handshake.
func dialWS(t *testing.T, serverURL, query string, header http.Header) (*websocket.Conn, *http.Response) {
	t.Helper()
	u := "ws" + strings.TrimPrefix(serverURL, "http") + "/data/" + query
	conn, resp, err := websocket.DefaultDialer.Dial(u, header)
	if err != nil {
		t.Fatalf("websocket dial failed: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, resp
}

// wsRoundTrip sends cmd and returns the decoded response and its raw JSON.
func wsRoundTrip(t *testing.T, conn *websocket.Conn, cmd string) (map[string]any, string) {
	t.Helper()
	if err := conn.WriteJSON(map[string]string{"cmd": cmd}); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	return response, string(raw)
}

func tokenCookie(cookies []*http.Cookie) *http.Cookie {
	for _, c := range cookies {
		if c.Name == "Token" && c.MaxAge >= 0 && c.Value != "" {
			return c
		}
	}
	return nil
}

func cookieHeader(token string) http.Header {
	return http.Header{"Cookie": {"Token=" + token}}
}

// TestSessionCookieScope verifies the login cookie reaches every UI endpoint
// (/web/, /data/, /download/) and cannot be read by page script.
func TestSessionCookieScope(t *testing.T) {
	rr := httptest.NewRecorder()
	authentication.SetCookieToken(rr, "abc", false)
	cookies := rr.Result().Cookies()

	c := tokenCookie(cookies)
	if c == nil {
		t.Fatalf("no Token cookie set: %v", cookies)
	}
	if c.Path != "/" {
		t.Errorf("Token cookie Path = %q, want \"/\"", c.Path)
	}
	if !c.HttpOnly {
		t.Error("Token cookie must be HttpOnly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("Token cookie SameSite = %v, want Lax", c.SameSite)
	}

	// Older versions set the cookie without a Path, i.e. Path=/web. The
	// browser would send that stale cookie first, so it must be expired.
	expiredLegacy := false
	for _, c := range cookies {
		if c.Name == "Token" && c.Path == "/web" && c.MaxAge < 0 {
			expiredLegacy = true
		}
	}
	if !expiredLegacy {
		t.Errorf("legacy Path=/web Token cookie is not expired: %v", cookies)
	}
}

// TestWebSocketAuthFromCookie verifies the UI WebSocket authenticates with the
// HttpOnly session cookie, rotates it on the handshake, and never exposes the
// token to page script.
func TestWebSocketAuthFromCookie(t *testing.T) {
	token := setupWebAuth(t, true)
	server := httptest.NewServer(newHTTPHandler())
	t.Cleanup(server.Close)

	conn, resp := dialWS(t, server.URL, "", cookieHeader(token))

	rotated := tokenCookie(resp.Cookies())
	if rotated == nil {
		t.Fatalf("handshake did not set a rotated Token cookie: %v", resp.Header.Values("Set-Cookie"))
	}
	if rotated.Value == token {
		t.Error("handshake did not rotate the token")
	}
	if rotated.Path != "/" || !rotated.HttpOnly {
		t.Errorf("rotated cookie must be HttpOnly with Path=/: %+v", rotated)
	}

	// Several messages on one connection all succeed.
	for range 2 {
		response, raw := wsRoundTrip(t, conn, "updateLog")
		if response["status"] != true {
			t.Fatalf("authenticated request failed: %s", raw)
		}
		if _, ok := response["token"]; ok {
			t.Errorf("WebSocket response exposes the session token to script: %s", raw)
		}
	}

	// The rotated token, as stored in the browser, opens the next connection.
	conn2, _ := dialWS(t, server.URL, "", cookieHeader(rotated.Value))
	if response, raw := wsRoundTrip(t, conn2, "updateLog"); response["status"] != true {
		t.Fatalf("rotated token was rejected: %s", raw)
	}
}

// TestWebSocketAuthRejected verifies requests without a usable session fail.
func TestWebSocketAuthRejected(t *testing.T) {
	tests := []struct {
		name      string
		webAccess bool
		query     func(token string) string
		header    func(token string) http.Header
	}{
		{
			name:      "no cookie",
			webAccess: true,
			query:     func(string) string { return "" },
			header:    func(string) http.Header { return nil },
		},
		{
			name:      "unknown token",
			webAccess: true,
			query:     func(string) string { return "" },
			header:    func(string) http.Header { return cookieHeader("not-a-token") },
		},
		{
			// Tokens in URLs leak into logs and history; only the cookie counts.
			name:      "token in URL",
			webAccess: true,
			query:     func(token string) string { return "?Token=" + token },
			header:    func(string) http.Header { return nil },
		},
		{
			name:      "user without web access",
			webAccess: false,
			query:     func(string) string { return "" },
			header:    cookieHeader,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token := setupWebAuth(t, tt.webAccess)
			server := httptest.NewServer(newHTTPHandler())
			t.Cleanup(server.Close)

			conn, _ := dialWS(t, server.URL, tt.query(token), tt.header(token))
			response, raw := wsRoundTrip(t, conn, "updateLog")
			if response["status"] != false {
				t.Fatalf("unauthenticated request succeeded: %s", raw)
			}
			if response["reload"] != true {
				t.Errorf("failed request should ask the UI to reload to the login page: %s", raw)
			}
		})
	}
}

// TestLogout verifies logout invalidates the session and clears the cookie.
func TestLogout(t *testing.T) {
	token := setupWebAuth(t, true)
	handler := newHTTPHandler()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/web/logout", nil)
	req.AddCookie(&http.Cookie{Name: "Token", Value: token})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code >= 300 {
		t.Fatalf("logout returned %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := authentication.GetUserID(token); err == nil {
		t.Error("token is still valid after logout")
	}
	cleared := false
	for _, c := range rr.Result().Cookies() {
		if c.Name == "Token" && c.Path == "/" && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("logout did not clear the Token cookie: %v", rr.Result().Header.Values("Set-Cookie"))
	}

	// Logout changes state, so it must not be reachable with GET.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/web/logout", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code == http.StatusOK || rr.Code == http.StatusNoContent {
		t.Errorf("GET /web/logout returned %d", rr.Code)
	}
}
