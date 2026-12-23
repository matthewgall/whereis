# Code Review Report

Generated: 2026-07-02
Scope: `whereis.gall.family` Go service, templates, Dockerfile, systemd unit, and config.

## Summary

The codebase is well-organized, uses idiomatic Go patterns, and has good test
coverage across packages. The architecture is clean: separate packages for store,
server, config, ratelimit, and templates. Main areas for improvement are
reducing duplication in the test suite, splitting the large admin template,
adding input validation, and improving context propagation into the store layer.
No critical issues were found.

---

## Findings

### High: `admin.html` has grown into a monolith

- **Priority:** High
- **Location:** `internal/templates/admin.html`
- **Observation:** The admin template contained HTML, CSS, and several hundred
  lines of inline JavaScript for people, credentials, admins, history, modals,
  color picker, theme toggle, and toasts. It was becoming hard to navigate and
  reason about.
- **Recommendation:** Split the page into embedded partial templates:
  `_admin_people.html`, `_admin_credentials.html`, `_admin_admins.html`,
  `_admin_history_modal.html`, `_admin_confirm_modal.html`, etc. Keep shared JS
  utilities in one partial and page-specific scripts near their markup.
- **Status:** Fixed. `admin.html` now composes partials:
  `_admin_head.html`, `_admin_header.html`, `_admin_people.html`,
  `_admin_credentials.html`, `_admin_admins.html`, `_admin_device_locations.html`,
  `_admin_integration_urls.html`, and `_admin_scripts.html`. The template loader
  was updated to register all `_*.html` partials with each page set.

### High: Test setup duplication in `server_test.go`

- **Priority:** High
- **Location:** `internal/server/server_test.go`
- **Observation:** Many tests repeated the same sequence: create person, create
  credential, login, extract CSRF, build request, add cookies, add CSRF header,
  record response. This made tests verbose and error-prone.
- **Recommendation:** Introduce small helpers such as `createTestPerson(t, srv,
  cookies, csrf)`, `createTestCredential(t, srv, cookies, csrf, personID)`, and
  `authedRequest(t, srv, method, path, body, cookies, csrf)`.
- **Status:** Fixed. `login`, `authedRequest`, `createTestPerson`, and
  `createTestCredential` helpers are in place and used across the suite.

### Medium: Store methods do not accept `context.Context`

- **Priority:** Medium
- **Location:** `internal/store/store.go` (multiple methods)
- **Observation:** Store methods like `CreatePerson`, `InsertLocation`, and
  `GetLocationsByPerson` called `context.Background()` internally. This prevented
  callers from propagating deadlines, cancellation, or request-scoped values.
- **Recommendation:** Add `ctx context.Context` as the first parameter to all
  public store methods and use it in `ExecContext`/`QueryContext` calls. Update
  handlers to pass `r.Context()`.
- **Status:** Fixed. All public `store` methods, plus `New` and the migration
  helpers, now accept a `context.Context`. HTTP handlers pass `r.Context()`.
  `cmd/whereis/main.go` wires a `signal.NotifyContext` through store setup,
  admin bootstrapping, and the background pruning goroutine.

### Medium: Input validation is inconsistent

- **Priority:** Medium
- **Location:** `internal/server/handlers.go:362`, `internal/server/handlers.go:369`
- **Observation:** `handleAPICreatePerson` trimmed the name but did not enforce a
  maximum length or validate the color format. `handleAPICreateCredential` did
  not validate the provider against the allowed set.
- **Recommendation:** Add validation helpers:
  - Person name: non-empty, max 100 chars.
  - Color: must match a hex color regex or be one of the presets.
  - Provider: must be one of `owntracks`, `traccar`, `webhook`.
  Return `400 Bad Request` with a clear message on failure.
- **Status:** Fixed. Added `internal/server/validate.go` with helpers and updated
  create/update handlers for people, credentials, and admins. Added
  `TestCreatePersonValidation`.

### Medium: CSRF token extraction in tests is fragile

- **Priority:** Medium
- **Location:** `internal/server/server_test.go:38`
- **Observation:** The `login` helper extracted the CSRF token by scanning the
  rendered HTML for `name="csrf-token" content="`. If the template formatting
  changed, tests would break cryptically.
- **Recommendation:** Set the CSRF token in a response header during login so
  tests can read it directly.
- **Status:** Fixed. `handleLogin` now sets `X-CSRF-Token` on the redirect
  response and the `login` test helper reads it from `rec.Header()`.

### Medium: Magic numbers remain in some tests

- **Priority:** Medium
- **Location:** `internal/server/server_test.go` (multiple)
- **Observation:** Tests pass literal durations such as `30*time.Minute` and
  `90*24*time.Hour` to `NewServer`. These duplicate the production defaults and
  make tests harder to update.
- **Recommendation:** Define test constants like `testStaleTimeout` and
  `testRetention` near `newTestServer`, or use the config defaults directly.

### Low: `escapeHtml` is duplicated across templates

- **Priority:** Low
- **Location:** `internal/templates/admin.html`, `internal/templates/index.html`
- **Observation:** Both templates define an identical `escapeHtml` JavaScript
  function.
- **Recommendation:** Move shared JS utilities into a small embedded script
  partial that both templates include.

### Low: `json` encoder error is silently ignored

- **Priority:** Low
- **Location:** `internal/server/handlers.go:572`
- **Observation:** `s.json` ignores the error returned by `json.NewEncoder(w).Encode(v)`.
- **Recommendation:** Log the encoding error so response-truncation bugs are
  visible in logs.

### Low: `whereis.service` lacks `Restart` limit and file logging

- **Priority:** Low
- **Location:** `whereis.service`
- **Observation:** The unit used `Restart=on-failure` with no rate limit. A
  persistent startup failure could cause a tight restart loop. It also relied on
  journald for logs rather than writing stdout/stderr to files.
- **Recommendation:** Add `StartLimitIntervalSec=60` and `StartLimitBurst=3`
  under `[Unit]`, and route stdout/stderr to files with `StandardOutput`,
  `StandardError`, and `LogsDirectory=`.
- **Status:** Fixed. Added burst limits and file logging to
  `/var/log/whereis/stdout.log` and `/var/log/whereis/stderr.log`.

### Low: `Dockerfile` does not pin Go module checksums beyond `go.sum`

- **Priority:** Low
- **Location:** `Dockerfile`
- **Observation:** `go mod download` is fine, but the build did not use
  `-mod=readonly`, so a mutated module cache could silently change behavior.
- **Recommendation:** Add `GOFLAGS=-mod=readonly` to the builder stage, or pass
  `-mod=readonly` to `go build`.
- **Status:** Fixed. The build now runs `CGO_ENABLED=0 GOFLAGS=-mod=readonly go
  build ...`. The Dockerfile base image was also bumped to `golang:1.26-alpine`
  (and runtime to `alpine:3.22`) when the Go modules were upgraded.

### Informational: Package-level constants could be centralized

- **Priority:** Informational
- **Location:** `internal/server/server.go`, `internal/store/store.go`
- **Observation:** Limits such as `maxSSEClients` and `maxHistoryRows` live in
  their respective packages. This is fine, but a `internal/limits` package or
  config-driven values could make them easier to discover and tune.
- **Recommendation:** Leave as-is for now; consider centralizing if more limits
  appear.

### Informational: Admin panel inline JS is not unit-testable

- **Priority:** Informational
- **Location:** `internal/templates/admin.html`
- **Observation:** The admin JavaScript is embedded in the template and can only
  be exercised through browser-level or integration tests.
- **Recommendation:** This is acceptable for the current scope. If the UI grows
  further, consider a small frontend build step or at least extract logic into
  testable pure functions in a separate file.

---

## Follow-up Code Review (2026-07-02)

A fresh pass after the context refactor and template split. `go vet ./...` and
`go test ./... -count=1` both pass. Coverage snapshot:

| Package | Coverage |
|---|---|
| `cmd/whereis` | 7.2% |
| `internal/common` | 89.5% |
| `internal/config` | 57.1% |
| `internal/ratelimit` | 91.3% |
| `internal/server` | 60.4% |
| `internal/store` | 71.8% |
| `internal/templates` | 73.1% |

### High: `handleHealthz` writes the body before setting the status code

- **Priority:** High
- **Location:** `internal/server/handlers.go`
- **Observation:** `handleHealthz` called `s.json(w, ...)` (which wrote the
  response body) and then called `w.WriteHeader(code)`. In Go's `http.ResponseWriter`
  the first `Write` implicitly sends a 200 status, so the later
  `WriteHeader` was ignored. When the database was down the endpoint returned
  HTTP 200 with a JSON `"status":"db error: ..."`, which could mislead load
  balancers and health checks.
- **Recommendation:** Set the status code before writing the body. Either call
  `w.WriteHeader(code)` first or refactor `s.json` to accept a status code.
- **Status:** Fixed. Added `jsonStatus(w, code, v)` which sets the content type,
  writes the header, then encodes the body. `handleHealthz` now returns 503 when
  the DB is unavailable. Added `TestHealthzUnavailable`.

### High: Rate limiter trusts `X-Forwarded-For` unconditionally

- **Priority:** High
- **Location:** `internal/ratelimit/ratelimit.go:clientIP`
- **Observation:** The limiter used the left-most entry of `X-Forwarded-For` as
  the client IP without checking whether the request came from a trusted proxy.
  In deployments where the service is exposed directly or behind an untrusted
  hop, an attacker could spoof the header to bypass per-IP rate limiting.
- **Recommendation:** Add a configurable list of trusted proxy CIDRs, or a flag
  such as `--behind-proxy`, and only inspect `X-Forwarded-For` / `X-Real-IP`
  when the immediate peer is trusted. Otherwise use `r.RemoteAddr`.
- **Status:** Fixed. Added `trusted_proxies` config, `WHEREIS_TRUSTED_PROXY`
  env var, and `-trusted-proxy` flag. `Limiter.SetTrustedProxies` parses CIDRs
  and `clientIP` walks `X-Forwarded-For` from right to left, stopping at the
  first untrusted address. Added unit tests and `TestTrustedProxyRateLimit`.

### Medium: `responseWriter` wrapper is defined but never used

- **Priority:** Medium
- **Location:** `internal/server/middleware.go`
- **Observation:** A `responseWriter` type that captured the written status code
  existed, but the `logging` middleware wrapped the original `ResponseWriter`
  directly, so status codes were never logged.
- **Recommendation:** Either wrap `w` with `responseWriter` in the logging
  middleware and log `statusCode()`, or remove the unused type.
- **Status:** Fixed. The logging middleware now wraps the writer and logs the
  status code. Added a `Flush` method so Server-Sent Events still work through
  the wrapper.

### Medium: `handleAPIPersonHistory` does not validate the time range

- **Priority:** Medium
- **Location:** `internal/server/handlers.go:handleAPIPersonHistory`
- **Observation:** The handler accepted `from` and `to` query parameters but did
  not reject `from > to` or enforce a maximum range length. A malformed or
  malicious client could request an inverted window.
- **Recommendation:** Return `400 Bad Request` if `from.After(to)` and cap the
  maximum range to the configured retention window (the handler already clamps
  `from` to the retention cutoff).
- **Status:** Fixed. The handler now returns 400 for inverted ranges. Added
  `TestPersonHistoryInvalidRange`.

### Medium: `NewServer` has a long positional argument list

- **Priority:** Medium
- **Location:** `internal/server/server.go:NewServer`
- **Observation:** `NewServer` previously accepted ten positional parameters
  (secret, secure cookies, title, timeout, precision, etc.). The call site in
  `cmd/whereis/main.go` was long and easy to get wrong when adding new settings.
- **Recommendation:** Pass a `config.Config` value (or a dedicated `ServerOpts`
  struct) instead of individual parameters. This also removes the duplication of
  server-config fields in the `Server` struct.
- **Status:** Fixed. `NewServer` now takes `(*store.Store, config.Config)`.
  Rate limiters are created inside the server from `cfg.RateLimit` and
  `cfg.TrustedProxies`. All call sites and tests were updated.

### Low: `ratelimit` reimplements standard-library string helpers

- **Priority:** Low
- **Location:** `internal/ratelimit/ratelimit.go`
- **Observation:** `stringsIndex` and `trimSpace` duplicated
  `strings.IndexByte` and `strings.TrimSpace`. The package already imported
  `strings`.
- **Recommendation:** Replace the custom functions with the standard-library
  equivalents and add tests for IPv6 `RemoteAddr` handling while touching this
  code.
- **Status:** Fixed. Replaced with `strings.Split`, `strings.TrimSpace`, and
  `net.SplitHostPort`. Added IPv6 and trusted-proxy tests.

### Low: `_layout.html` is parsed twice by the template loader

- **Priority:** Low
- **Location:** `internal/templates/templates.go:Load`
- **Observation:** `template.ParseFS(templateFS, "_*.html")` matches
  `_layout.html`, so it is parsed once as the base layout and again as a
  partial. `AddParseTree` overwrites the existing layout tree with identical
  content, but the behaviour is surprising and fragile.
- **Recommendation:** Parse partials with a glob that excludes the layout, e.g.
  `template.ParseFS(templateFS, "_*.html", "!_layout.html")` is not supported by
  `ParseFS`; instead build the partial list explicitly from `embed.FS` entries
  or keep `_layout.html` as the only base template and name other partials with
  a different prefix/glob.

### Low: Several previously noted cleanups are still outstanding

- **Priority:** Low
- **Location:** multiple files
- **Observation:** The items below were raised in earlier reviews. JSON encode
  errors and the custom `ratelimit` string helpers are now fixed; the rest are
  still worth batching.
- **Recommendation:**
  - Move the shared `escapeHtml` JS helper into a reusable script partial
    (`internal/templates/index.html`, `_admin_scripts.html`).
  - Define test constants for timeouts/retention instead of repeating
    `30*time.Minute`, `90*24*time.Hour`, etc. in `server_test.go`.
- **Status:** Partially done. The `GOFLAGS=-mod=readonly` Dockerfile change is
  complete. The `escapeHtml` shared partial and test constants remain.

### Informational: `cmd/whereis` coverage is very low

- **Priority:** Informational
- **Location:** `cmd/whereis/main.go`
- **Observation:** `cmd/whereis` has only 7.2% statement coverage, exercising
  only `resolveConfigPath`. The flag/env/config precedence logic, admin
  bootstrapping, pruning goroutine, and shutdown sequence are untested.
- **Recommendation:** Refactor the non-`main` functions (`ensureAdmin`,
  `pruneLocations`) to be pure enough to unit-test, and add an integration test
  that starts the binary with a temp database and exercises `-version` and
  `-reset-admin-password`.

### Informational: `config.ApplyEnv` only covers a subset of fields

- **Priority:** Informational
- **Location:** `internal/config/config.go`
- **Observation:** Environment variables exist for the core settings but not for
  rate limits, history retention, public-map precision, or stale timeout (the
  code does parse the latter three, but only `WHEREIS_STALE_TIMEOUT` is
  implemented). The precedence story in the README implies env overrides work
  for all settings.
- **Recommendation:** Decide whether every config value should be overridable
  by env, document the decision, and either add the missing env vars or update
  the README table to show which settings are env-configurable.

## Next Steps

1. Batch the remaining smaller cleanups:
   - Extract the shared `escapeHtml` JavaScript helper into a reusable partial.
   - Replace magic timeout/retention literals in `server_test.go` with test
     constants.
2. Improve `cmd/whereis` and config env-var test coverage.
3. Continue monitoring for new duplication as the admin UI grows.
