# Instructions for Agents

This file consolidates critical learnings, architectural decisions, security guidelines, and performance optimizations for the codebase. Always consult this file before making changes.

## Environment & Build
* **Prerequisites**:
    * **Go version**: 1.26 or newer is required.
    * **FFmpeg**: Required for streaming functionality. Install with `sudo apt-get update && sudo apt-get install -y ffmpeg`.
    * **Packages**: Always use `sudo` for `apt-get` commands.
* **Building**:
    * Run `make build` to compile backend and frontend. Output binaries are in `bin/`.
    * **Always run `make build` before running tests** to ensure embedded assets (e.g., compiled TypeScript, generated Go code) are up-to-date.
* **Artifacts & Scope**:
    * **Do not edit**: Files in `bin/`, `build/`, `dist/`, `node_modules/`, or generated files like `src/internal/m3u-parser/regexp2go_*.go`.
    * **Edit Source**: Modify code in `src/`, `cmd/`, or `ts/`.
    * **Scope**: Instructions in this file apply to the entire repository.

## Code Structure & Conventions
* **Function Size**: All functions should be small and easy to understand. Try to keep them under a hundred lines or so.

## Architecture & Logic
* **XEPG & XMLTV**:
    * **Streaming Pattern**: Use the `yield` callback pattern (`func(*Program) error`) instead of appending to slices for large datasets (e.g., `getProgramData`).
    * **Atomic Writes**: When generating files (like XMLTV), write to a temporary file (`.tmp`) first and rename upon success to ensure data integrity.
    * **Optimization**:
        * `createXEPGDatabase` uses ID-based indexing (strings) for maps to reduce heap allocations.
        * `performAutomaticChannelMapping` uses `xmltvNameIndex` for O(1) lookups.
* **WebDAV**:
    * **Plex Naming**: `generateFileStreamInfos` enforces strict naming (`Series - SXXEXX`) and sanitizes filenames (spaces preserved, slashes replaced).
    * **Image Handling**: `uploadLogo` validates extensions against an allowlist and uses `filepath.Base` for sanitization.
    * **Modification Time Logic**:
        * **Priority Order**:
            1. **JSON Cache**: Check the `mod_time` in the `filecache` JSON sidecar file.
            2. **M3U Internal**: Check M3U attributes (e.g., `time`, `date`, `mtime`).
            3. **HTTP HEAD**: Perform a HEAD request to the stream URL.
            4. **HTTP GET (Partial)**: Perform a partial GET request (first 1MB) and check headers.
            5. **JSON File Stat**: Use the modification time of the `filecache` JSON file itself.
            6. **M3U File Stat**: Use the modification time of the source M3U file.
        * **Persistence**: The determined modification time is always written back to the JSON cache file to ensure consistency.
* **M3U8 Parser**:
    * **Pre-allocation**: `ParseM3U8` uses `strings.Count` to estimate segment count and pre-allocate slices.
* **Concurrency**:
    * **SSDP**: Manages multiple advertisers (root, WebDAV) in a single goroutine.
    * **Buffers**: `handleTSStream` reuses a single pre-allocated buffer for packet processing to minimize GC.

## Security & Robustness
* **Authentication**:
    * **Timing Attacks**: `UserAuthentication` iterates all registered users regardless of a match and uses `crypto/subtle.ConstantTimeCompare`.
    * **Passwords**: Use `bcrypt`. Legacy HMAC-SHA256 passwords are lazily migrated to bcrypt upon successful login.
    * **URL Auth**: Credentials can be extracted from URL query parameters (`username`, `password`).
    * **Token Validation**: `CheckTheValidityOfTheTokenFromHTTPHeader` retrieves tokens via `r.Cookie("Token")`.
    * **Session Cookie**: The web UI session is the `Token` cookie: `HttpOnly`, `SameSite=Lax`, `Path=/` (so it reaches `/data/` and `/download/`). Set it only via `authentication.SetCookieToken`, which also expires the legacy `Path=/web` cookie. Page script must never read or write it; logout is `POST /web/logout`.
    * **WebSocket Auth**: `/data/` authenticates once on the handshake from the cookie (`newWebSocketSession`), rotating the token via `Set-Cookie` on the handshake response; messages are authorized without rotating. Never accept the token from the URL or return it in WebSocket responses.
* **Secrets in Logs and Traces**:
    * Stream, segment, provider and logo URLs often carry credentials in userinfo or the query string. Pass them through `redactURL` (`src/redact.go`) before they reach a log line or a trace: `showInfo`/`showDebug`/`ShowError` text, span attributes (`attribute.String`, `span.SetAttributes`, event attributes) and errors given to `span.RecordError`. Spans are exported over OTLP, so they need the same care as logs.
    * `net/http` client errors are `*url.Error` values whose message embeds the full URL: record them with `span.RecordError(redactError(err))`.
    * Outgoing HTTP clients must come from `NewHTTPClient`, whose otelhttp transport uses `redactingTracerProvider` (`src/trace_redact.go`) to redact the `url.full` attribute. A client built with plain `otelhttp.NewTransport` leaks query tokens.
    * Playlist bodies are logged via `summarizeM3U8`, never raw.
    * `src/redact_trace_test.go` checks exported spans with `tracetest.NewInMemoryExporter`; extend it when adding a span that carries a URL.
* **Content-Security-Policy**:
    * The web UI CSP (`securityHeadersMiddleware`) has no `'unsafe-inline'` in `script-src`. Never add inline `<script>` blocks, `on*=` attributes, `setAttribute("on...", ...)`, or `javascript:` URLs to `src/html/*.html` or `ts/`. Attach handlers with `addEventListener` and closures (see `markChangedOnChange`/`openPopUpOnClick` in `ts/base_ts.ts`); never build JS from strings.
    * `playwright_tests/csp.spec.ts` fails on any CSP violation, console error or alert; extend it when adding UI.
* **HTML Injection**:
    * Render untrusted data (M3U/XMLTV content such as channel names and group titles, file paths, log lines, user input, server-reported values such as addresses built from the `Host` header) with `setText`/`setMultilineText` (`ts/base_ts.ts`) or `textContent`/`innerText`/`value`, never `innerHTML`. `innerHTML` is only for trusted translation strings from `src/html/lang/*.json` (some contain `<br>`/`<a>`): `PopupContent.descriptionHTML`, `createTitle`, settings/wizard labels.
    * Server values sent to the UI are plain text: use `\n` for line breaks, not `<br>` or `&nbsp;` (log lines render in `<pre>`).
    * `playwright_tests/xss.spec.ts` feeds markup through every data path and fails if any is parsed; extend it when rendering new data.
    * The compiled `ts/*.ts` files are Go templates: never write a template action (double curly braces) in a comment or string other than a translation key.
* **Input Validation**:
    * **File Uploads**: Strictly validate file extensions and content types. Sanitize filenames to prevent path traversal.
    * **Host Header**: Never store a request's `Host` in global state. `System.Domain` is the configured address (`setConfiguredDomain`, from `HostName`/`HostIP`) and is used for shared or stored output (the M3U file, image cache, logo URLs). Responses use `requestDomain(r)` (validated `Host`, falling back to `System.Domain`), passed explicitly as a `domain` parameter (e.g. `buildM3UToWriter`, `getLineup`, `createStreamingURL`, `webAddresses`).
    * **Network**:
        * **SSRF**: Block loopback and link-local addresses.
        * **IP Resolution**: `getClientIP` prioritizes `X-Real-IP` then `X-Forwarded-For` only when the request originates from a private/loopback address.
* **DoS Prevention**:
    * **WebSockets**: Enforce a 32MB read limit (`conn.SetReadLimit(33554432)`).
    * **File Downloads**: Stream files using `io.Copy` or `http.ServeFile`; do not read entire files into memory.
    * **Rate Limiting**: Use Fixed Window or Token Bucket algorithms; avoid naive "last seen" updates that ban legitimate active users.

## Performance & Memory Optimization
* **Allocations**:
    * **Strings**: Use `strings.IndexByte`, `strings.Cut`, or `strings.HasPrefix` instead of `strings.Split`, `strings.Join`, or `url.Parse` in hot loops.
    * **Slices/Maps**: Always pre-allocate with `make(..., size)` or `cap(len(...))` if the size is known.
    * **Zero-Allocation**:
        * Use `parser.NextInto` to parse directly into a caller-supplied buffer.
        * Use `hash/maphash` (with `uint64` keys) for ephemeral hashing instead of `crypto/md5`.
* **Patterns**:
    * **Logging**: Wrap `fmt.Sprintf` calls in debug level checks (`if System.Flag.Debug >= level`) to avoid formatting overhead when disabled.
    * **Standard Lib**: Use the `slices` and `maps` packages (Go 1.21+) for operations.
    * **Equality**: Use `github.com/google/go-cmp` for comparisons.
    * **Sorting**: When sorting with pointers, allocate a new slice for the result; do not rebuild in-place.

## Testing
* **Context**:
    * Use `t.Context()` instead of `context.Background()` in tests.
* **State Isolation**:
    * Use `t.Cleanup` to restore global state (`Settings`, `System`) after tests.
    * Explicitly reset singletons like `filecache.Reset()`.
    * Tests involving `authentication.Init` must use `os.MkdirTemp` for isolation.
* **Integration**:
    * Run integration tests in `cmd/e2e-streaming-test`.
    * Mock WebDAV data using `map[string]string`.
* **Generated Code**:
    * Run `make generate` to install dependencies (`regexp2go`, `bytespool`) and generate code before running tests.
    * Verify `//go:generate` directives are respected.
