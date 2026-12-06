# Instructions for Agents

This file consolidates critical learnings, architectural decisions, security guidelines, and performance optimizations for the codebase. Always consult this file before making changes.

## Environment & Build
* **Prerequisites**:
    * **Go version**: 1.26 or newer is required.
    * **FFmpeg**: Required for streaming functionality. Install with `sudo apt-get update && sudo apt-get install -y ffmpeg`.
    * **Packages**: Always use `sudo` for `apt-get` commands.
* **Building**:
    * Run `make build` to compile backend and frontend. Output binaries are in `bin/`.
    * **Formatting**: CI runs `make format-check` (`gofmt-check` for Go, excluding generated `regexp2go_*.go`, plus `prettier-check` for JS/TS). Run `gofmt -w` on every Go file you touch and `make format-check` before committing.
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
        * **SSRF**: Make every outbound request with `NewHTTPClient()`; never build an `http.Client` or `http.Transport` directly. Its dialer checks the resolved IP in `Control` (`ssrfControl`), so DNS rebinding and redirect hops are covered. Loopback, link-local and unspecified addresses are always refused unless `XTEVE_ALLOW_LOOPBACK` is set; the opt-in `Settings.BlockPrivateNetworks` also refuses RFC1918, CGNAT `100.64.0.0/10` and IPv6 ULA. `errSSRFBlocked` errors are never retried.
        * **Trusted URLs**: Only URLs the user typed into settings (provider M3U, XMLTV, HDHomeRun tuner) may be exempted from `BlockPrivateNetworks`, via `withTrustedURL(ctx, url)`. Never exempt URLs read from file content (stream, segment, logo URLs) or redirect targets.
        * **Settings on other goroutines**: Code that runs on a transport goroutine (dialers, `Control` hooks) must not read `Settings` directly; snapshot the value into the request context on the caller's goroutine (see `ssrfPolicyTransport`).
        * **IP Resolution**: `getClientIP` prioritizes `X-Real-IP` then `X-Forwarded-For` only when the request originates from a private/loopback address.
* **DoS Prevention**:
    * **WebSockets**: Enforce a 32MB read limit (`conn.SetReadLimit(33554432)`).
    * **File Downloads**: Stream files using `io.Copy`, `http.ServeFile` or `http.ServeContent`; do not read entire files into memory. When serving from a folder, take only `filepath.Base` of the request path, `os.Open` + `Stat` and return 404 unless `Mode().IsRegular()`, and set `X-Content-Type-Options: nosniff` (see `serveImageFile`). Served images keep the sandbox CSP.
    * **Rate Limiting**: Use Fixed Window or Token Bucket algorithms; avoid naive "last seen" updates that ban legitimate active users.

## Untrusted Upstream Data
Provider M3U/M3U8/XMLTV files, stream, segment and image servers, and everything they send (bodies, URLs inside them, `Content-Disposition`, `Content-Length`, `Range` handling) are attacker-controlled. Every change that touches them must keep these rules, and add a regression test that feeds the hostile case.
* **Bound every read**: Wrap bodies in `io.LimitReader(r, limit+1)` and fail when more than `limit` arrives; never trust `Content-Length` or a server honouring `Range`. Existing limits: `maxPlaylistDownloadSize` (32MB), `maxSegmentDownloadSize` (64MB, `readLimitedSegment`), `maxImageSize` (10MB), `maxProviderDownloadSize` (also applied to *decompressed* gzip), `TailCacheSize`.
* **Bound every wait**: The shared transport sets `ResponseHeaderTimeout` (15s). Long-lived stream bodies are read through `newIdleTimeoutReader` (30s with no data aborts, then the normal retry path runs). One-off downloads use `context.WithTimeout`. A new upstream read must not be able to hold a tuner slot or goroutine forever.
* **Bound every loop and number**: Values from upstream that drive loops, sleeps or retries are validated and capped: HLS playlist-to-playlist hops (`maxPlaylistHops`, reset when a media segment completes), segment durations (`parseSegmentDuration` rejects NaN/Inf/negative and clamps to 60s), redirects (10). Always reject NaN/Inf when parsing floats from untrusted input.
* **No panics on bad input**: A panic in a stream goroutine kills the whole process. Never discard errors from constructors such as `http.NewRequestWithContext` (`req, _ :=`); return the error instead. Parse headers with the standard library (`mime.ParseMediaType`, `url.Parse`), not hand-rolled `strings.Split`/index arithmetic, and reduce any server-supplied filename with `filepath.Base` (normalise `\` first) and reject `.`/`..`.
* **Failed constructors**: When a call such as `Create`/`Open` returns an error, do not use or `Close` the returned value.
* **Response bodies**: Close `resp.Body` on every path, including non-2xx responses that are retried and errors that come with a non-nil `resp`. `206 Partial Content` is a success when a `Range` was sent.
* **Locks**: Never hold a mutex across network I/O to an untrusted server; snapshot the work under the lock, do the I/O unlocked, then merge results under the lock (see `imgcache` `Caching`).
* **Caching fetched content**: Only cache allow-listed extensions (`imgcache.allowedImageExts`) so attacker-chosen types such as `.html` are never served from xTeVe's origin, and write via `os.CreateTemp` + `os.Rename`.
* **Generating line-based formats**: Every value interpolated into M3U output goes through `sanitizeM3UValue` (CR/LF and `"` neutralised) so it cannot break out of an attribute or inject lines. Apply the same idea to any other text format we emit.
* **Parsing line-based formats**: Recognise tags (`#EXTINF`, `#EXTGRP:`, ...) only at the start of a line (after optional spaces/tabs). Never `strings.Split` or regex-search a whole file for a tag token: the token inside a channel name is data (see `splitChannelBlocks`, `findExtGrp`).
* **Secrets in logs and traces**: Stream, segment, provider and logo URLs routinely carry credentials in the query string or userinfo. Log URLs only through `redactURL`, and playlists only through `summarizeM3U8`, at every debug level. Never log a raw URL, request URL or playlist body. Traces are exported over OTLP and get the same care:
    * Span attributes and event attributes (`attribute.String`, `span.SetAttributes`, `trace.WithAttributes`) that hold a URL go through `redactURL`.
    * `net/http` client errors are `*url.Error` values whose message embeds the full URL: pass them through `redactError` before `span.RecordError`, `ShowError`, `showInfo` or returning them to a stream client.
    * `NewHTTPClient`'s otelhttp transport uses `redactingTracerProvider` (`src/trace_redact.go`) to redact the `url.full` attribute; plain `otelhttp.NewTransport` leaks query tokens.
    * `src/redact_trace_test.go` checks exported spans with `tracetest.NewInMemoryExporter` and logged errors with `captureLogs`; extend it when adding a span or log line that carries a URL.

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
* **Fuzzing**: Untrusted-input code has fuzz targets that assert the "Untrusted Upstream Data" rules as properties (limits, bounded waits, safe filenames, no secrets in errors or logs), not just "no panic": `src/fuzz_parsers_test.go`, `src/fuzz_http_test.go`, and `fuzz_test.go` in `src/mpegts`, `src/internal/imgcache` and `src/internal/m3u-parser`. Their seed corpora and `testdata/fuzz/` regression inputs run with every `go test`. `make fuzz FUZZTIME=60s` fuzzes all of them; for one, `go test ./src -run '^$' -fuzz '^FuzzName$' -fuzztime 60s -fuzzminimizetime 10s`. Commit inputs the fuzzer writes to `testdata/fuzz/` along with the fix. When adding code that parses or fetches upstream data, add a target or extend one.
    * HTTP targets use `newFuzzUpstream`, a raw TCP server that answers with fuzzed bytes; every `NewHTTPClient` dial goes to it, so fuzzed URLs and redirects never reach the network. Wrap the call under test in `startFuzzWatchdog`: Go's fuzzer has no per-input timeout, so without it a hang stalls silently.
    * A stall with "0/sec" is usually the fuzzer minimizing a large input (default up to 60s). Pass `-fuzzminimizetime`.
* **Tunable Limits**: Limits and timeouts that tests need to shorten (`maxSegmentDownloadSize`, `maxHLSSegmentDuration`, `streamIdleReadTimeout`, `responseHeaderTimeout`, `hlsSegmentRetryDelay`, `hlsPlaylistPollInterval`, ...) are package-level `var`s (not `const`). Tests override them and restore them with `t.Cleanup`; a test that changes a transport setting builds a fresh client with `newHTTPClientWithTransport(newXTeVeTransport())` instead of mutating the shared one.
* **Flakiness**: Do not assert on state that background cleanup may remove (e.g. the stream buffer folder after the client disconnects); capture what you need before triggering the teardown. Run new concurrency/streaming tests with `-count=50 -race` before relying on them.
* **Integration**:
    * Run integration tests in `cmd/e2e-streaming-test`.
    * Mock WebDAV data using `map[string]string`.
* **Generated Code**:
    * Run `make generate` to install dependencies (`regexp2go`, `bytespool`) and generate code before running tests.
    * Verify `//go:generate` directives are respected.
