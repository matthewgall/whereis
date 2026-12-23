# Security Audit Report

Generated: 2026-07-02
Scope: `whereis.gall.family` Go service, Dockerfile, systemd unit, templates, and config.

## Summary

The project follows good baseline practices: bcrypt for admin passwords, SHA-256 for
device tokens, HttpOnly session cookies, per-IP rate limiting, CSRF protection on
admin mutations, and schema migrations. The main remaining risks are operational
(plaintext secrets in shell history, unauthenticated map by default) and a handful
of resource-exhaustion edges (unbounded SSE clients, unbounded history query
results). No critical remote-code-execution or SQL-injection issues were found.

---

## Findings

### Medium: Default listen address binds all interfaces

- **Severity:** Medium
- **Location:** `internal/config/config.go:34`
- **Issue:** The default `addr` was `:8080`, binding all network interfaces. On a
  machine with a public interface, the admin panel and map could be exposed before
  the operator configured a reverse proxy or firewall.
- **Recommendation:** Change the default to `127.0.0.1:8080` so the service is
  localhost-only by default. Operators who want external access can explicitly set
  `-addr :8080`.
- **Status:** Fixed in `internal/config/config.go`, `config.example.yaml`, and
  `Dockerfile` sets `WHEREIS_ADDR=:8080` for container use.

### Medium: Admin password reset flag can leak password to shell history

- **Severity:** Medium
- **Location:** `cmd/whereis/main.go:49`
- **Issue:** `-admin-password` accepts a password on the command line. Even though
  the tool does not print it, shells typically record command-line arguments in
  history files.
- **Recommendation:** Keep `-reset-admin-password` for generated passwords, but
  either remove `-admin-password` or read the password from stdin / a file instead
  of a flag.

### Medium: SSE endpoint has no client limit

- **Severity:** Medium
- **Location:** `internal/server/events.go:21`
- **Issue:** `Broadcaster.Subscribe()` registered any client without a limit. An
  unauthenticated attacker (or a buggy client) could open many SSE connections,
  leaking memory and CPU during broadcast loops.
- **Recommendation:** Add a maximum number of concurrent SSE clients (e.g. 100)
  and reject new subscriptions once the limit is reached.
- **Status:** Fixed. `maxSSEClients = 100` added; `Subscribe()` returns `nil` when
  full and `handleEvents` returns `503`.

### Medium: History endpoint can return an unbounded result set

- **Severity:** Medium
- **Location:** `internal/server/handlers.go:82`
- **Issue:** `handleAPIPersonHistory` clamped the time range to the retention window
  but did not limit the number of rows returned. A high-frequency device could
  produce a very large JSON response and slow query.
- **Recommendation:** Add a `LIMIT` (e.g. 1000 rows) to `GetLocationsByPerson` and
  support pagination if needed.
- **Status:** Fixed. `maxHistoryRows = 1000` added to the store query.

### Low: `jsonError` can leak internal details

- **Severity:** Low
- **Location:** `internal/server/handlers.go:560`
- **Issue:** The generic `jsonError` helper wrote `err.Error()` directly to the
  response. Some database or filesystem errors may contain paths or internal state.
- **Recommendation:** For 5xx errors, log the detailed error server-side and return
  a generic message such as `"internal server error"`. Keep detailed messages only
  for 4xx client errors.
- **Status:** Fixed. `jsonError` now logs 5xx details and returns
  `"internal server error"`.

### Low: Webhook token can be sent in query string

- **Severity:** Low
- **Location:** `internal/server/handlers.go:248`
- **Issue:** `tokenFromRequest` reads the token from the `Authorization` header or
  the `token` query parameter. Query strings are commonly logged by proxies and
  web servers.
- **Recommendation:** Document that the `Authorization: Bearer` header is the
  preferred method and consider deprecating the query-parameter form for new
  integrations.

### Low: Generated session secret is logged as a warning

- **Severity:** Low
- **Location:** `cmd/whereis/main.go:72`
- **Issue:** When `WHEREIS_SESSION_SECRET` is unset, the service generates a random
  secret and logs a warning. While not a secret leak, it encourages an operational
  state where sessions are invalidated on every restart.
- **Recommendation:** Keep the warning but consider refusing to start in production
  unless a session secret is configured.

### Low: systemd sandboxing could be tightened

- **Severity:** Low
- **Location:** `whereis.service`
- **Issue:** The unit had basic hardening (`NoNewPrivileges`, `PrivateTmp`,
  `ProtectSystem`, `ProtectHome`) but lacked additional restrictions.
- **Recommendation:** Add `ProtectKernelTunables=yes`,
  `ProtectKernelModules=yes`, `ProtectControlGroups=yes`,
  `RestrictSUIDSGID=yes`, `RestrictRealtime=yes`, and `MemoryMax=256M`.
- **Status:** Fixed in `whereis.service`.

### Informational: Public map is unauthenticated by default

- **Severity:** Informational
- **Location:** `internal/config/config.go:40`
- **Issue:** `public_map_requires_auth` defaults to `false`. This is an intentional
  design choice for a family dashboard, but operators may not realize the map is
  world-readable if the service is exposed.
- **Recommendation:** Already documented in README; consider adding a log message
  on startup noting whether the map is public or authenticated.

### Informational: Device tokens use SHA-256 instead of bcrypt

- **Severity:** Informational
- **Location:** `internal/store/crypto.go:21`
- **Issue:** Device tokens are stored as SHA-256 hashes, not bcrypt. This is an
  accepted trade-off because tokens are high-entropy UUIDs and ingestion endpoints
  need low latency, but it is weaker than bcrypt if a token is ever reused or
  low-entropy.
- **Recommendation:** Document this trade-off and ensure tokens are always
  generated with full UUID entropy.

---

## Next Steps

1. Change the default bind address to `127.0.0.1:8080`.
2. Cap SSE subscribers and history result sizes.
3. Replace the `-admin-password` flag with stdin/file input.
4. Sanitize 5xx error responses.
5. Tighten the systemd unit and add startup logging about public/authenticated map
   mode.
