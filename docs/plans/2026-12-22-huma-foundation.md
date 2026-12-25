# Plan: Huma Foundation, `/notify`-Only Surface, and Apprise Differential Test Harness

> Branch: `feat/huma-foundation` (never commit directly to or auto-merge into `main`).
> Every PR must be focused, isolated, and human-reviewable.

## Goals

1. Solidify the Ardan Labs / Huma v2 + Chi v5 architecture for `pover` while keeping **Pushover only** (currently in production use).
2. Restrict the HTTP API surface to `POST /notify`, `GET /status` (for the scratch container `healthcheck`), and Huma's `/docs` + `/openapi.json` — **drop `GET /details`**.
3. Keep the current JSON `POST /notify` feature set (`urls` as string or array, `title`, `body`, `type`, `format`, `APPRISE_STATELESS_URLS`) and record all future `/notify` features and notification services in `docs/roadmap.md`.
4. Build a multi-layer test harness — including a shared plugin conformance suite (`plugintest`) and a Docker Compose black-box integration + **Apprise differential compatibility** suite using `caronc/apprise:v2.4.0` as the oracle.
5. Update `AGENTS.md` with the Go/testing conventions and strict human-review / PR isolation rules.

---

## Architecture & Conventions

Adopt the repository layout and conventions from the reference Go service architecture:

```text
.
├── AGENTS.md
├── CLAUDE.md
├── Dockerfile
├── README.md
├── docker-compose.yml
├── justfile
├── docs/
│   ├── plans/
│   │   └── 2026-12-22-huma-foundation.md
│   └── roadmap.md
├── src/
│   ├── cmd/
│   │   └── pover/
│   │       ├── main.go
│   │       └── main_test.go          # Black-box Docker Compose + Apprise differential tests
│   └── internal/
│       ├── foundation/
│       │   ├── httpserver/           # Huma API setup, Apprise-compatible APIError, graceful server, GET /status, Healthcheck
│       │   └── logger/               # envconfig-driven slog logger
│       ├── notify/                   # Registry, Plugin/Target interfaces, Service, POST /notify Huma handler
│       └── plugins/
│           ├── plugins.go            # Built-in plugin registration (Pushover only in this PR)
│           ├── plugintest/           # Shared conformance test suite every plugin must pass
│           └── pushover/             # Pushover plugin + wire-contract & conformance tests
└── test/
    └── mockupstream/                 # Scratch Go HTTPS/HTTP recording server + ephemeral CA for Compose tests
```

### Go & Testing Conventions (also codify in `AGENTS.md`)

- **Flat error handling**: check specific sentinel errors first (`if errors.Is(err, ...)`), followed by a separate generic `if err != nil` check (avoid nesting `errors.Is` inside `if err != nil`).
- **Inline clarity**: prefer inlining straightforward method logic rather than extracting tiny private helpers when inline flow is clearer.
- **Credential safety**: notify URLs carry credentials; never log them or return them in responses or error messages. Refer to URLs strictly by position (`url 0`).
- **Strict validation**: reject unsupported schemes and unknown URL query parameters with `400` rather than silently ignoring them.
- **Test naming & structure**:
  - Organize test cases into `happyPath` and `unhappyPath` subtests.
  - Always use `camelCase` for test names (e.g. `TestServiceNotify`, no underscores) and subtest names (e.g. `happyPath`, `unhappyPath`, `missingBody`, `invalidType` — no spaces or underscores).
  - Always use `t.Context()` in tests instead of `context.Background()`.
  - Use `github.com/stretchr/testify` (`assert` / `require`) and `net/http/httptest`.
  - Integration tests in `src/cmd/pover/main_test.go` target the running Docker Compose stack directly instead of calling `Run()`.
- **Image rules**: never use Alpine-based images (build stages included) — Debian, distroless, or scratch only. Pin exact versions, never `latest`.
- **PR & human review policy**:
  - **Never commit directly to or auto-merge to `main`.**
  - Every change must go through a PR and be reviewed by a human before merge.
  - Every PR must be small, isolated, and human-reviewable — implement each future notification service or feature in its own dedicated PR.

---

## Implementation Steps

### 1. Restrict API Surface to `/notify` + `/status` + Huma `/docs`

- Remove `GET /details` from `src/internal/notify/handlers.go`, `DetailsProvider`, `DetailsResponse`, `DetailsResponseBody`, and `Service.Details` / `WithVersion` (unless version is kept for `huma.DefaultConfig` only).
- Simplify `notify.Plugin` in `src/internal/notify/plugin.go` by removing `SchemaInfo`, `PluginDetails`, and `ArgSpec`:
  ```go
  type Plugin interface {
      Name() string
      Schemes() []string
      Parse(u *url.URL) (Target, error)
  }
  ```
- Update `Registry`, `Service`, `src/internal/plugins/pushover/pushover.go`, `src/cmd/pover/main.go`, and unit tests accordingly.
- Ensure `POST /notify` keeps:
  - `urls` accepting either a JSON string (comma/whitespace-delimited, matching Doco-CD) or JSON array of strings.
  - `title`, `body` (required), `type` (`info`, `success`, `warning`, `failure`), `format` (`text`, `markdown`, `html`).
  - `APPRISE_STATELESS_URLS` fallback when `urls` is omitted.
  - Status codes: `200` all delivered, `400` invalid input/URL/scheme/param, `424` delivery failed, with Apprise-compatible `{"error": ...}` error body and zero credential leakage.
- Keep `GET /status` (`200` healthy / `417` degraded) for `pover healthcheck`, and Huma `/docs` + `/openapi.json`.

### 2. Shared Plugin Conformance Suite (`plugintest`) & Pushover Hardening

- Create `src/internal/plugins/plugintest` exporting a reusable conformance helper (e.g. `RunConformance(t *testing.T, cfg Config)`) that tests every plugin for:
  - Non-empty `Name()` and at least one scheme in `Schemes()`.
  - Unknown query parameter rejection without leaking secret tokens in the error.
  - Malformed / missing-credential URLs rejected without leaking secret tokens.
  - Upstream HTTP failure (`400`/`500`) returns an error that never contains secret tokens.
  - Canceled `context.Context` causes `Send` to fail promptly without leaking secrets.
- Update `pushover` to support functional options (`WithEndpoint`, `WithHTTPClient`) while keeping `New(...)` ergonomic so future plugins with dynamic hosts (Discord, Slack, ntfy, Gotify, webhooks) follow the same injection pattern.
- Run `plugintest.RunConformance` from `src/internal/plugins/pushover/pushover_test.go` alongside Pushover's wire-contract tests (exact form encoding, UTF-8 truncation at 250/1024 runes ending in `…`, devices, priorities, sound, url, url_title, Doco-CD payload).

### 3. Docker Compose Test Harness & Apprise Differential Tests

- Create `test/mockupstream/` (self-contained Go binary + `Dockerfile` using `golang:1.27.3-trixie` -> `scratch`):
  - On startup, generates an ephemeral test-only CA cert + leaf TLS cert valid for configured SANs (default `api.pushover.net`, configurable via `MOCK_HOSTS`) and writes the CA PEM to `/certs/ca.crt` (path configurable via `CA_OUT_PATH`).
  - Serves HTTPS on `:443` recording every request (method, host, path, query, headers, raw body, parsed form values) and returning a configurable status/body (default `200` `{"status":1}`).
  - Serves an HTTP control API on `:9000`:
    - `GET /_health` -> `200 ok`
    - `GET /_requests` -> JSON array of recorded requests
    - `DELETE /_requests` -> clears recorded requests
    - `POST /_response` -> sets next/default upstream status & body (e.g., simulate Pushover `400 {"status":0,"errors":["application token is invalid"]}`)
  - Include unit tests in `test/mockupstream/` (`go test -race ./test/...`).
- Create `docker-compose.yml`:
  - `mock-upstream`: builds `./test/mockupstream`, mounts shared `certs` volume at `/certs`, publishes control port `9000` (configurable), and registers network alias `api.pushover.net`.
  - `pover`: builds `.` (the real unmodified `scratch` image!), mounts `certs` read-only at `/certs:ro`, sets `SSL_CERT_FILE=/certs/ca.crt`, publishes `8000`, depends on `mock-upstream` healthy.
  - `apprise`: uses pinned `caronc/apprise:v2.4.0`, mounts `certs` read-only at `/certs:ro`, sets `REQUESTS_CA_BUNDLE=/certs/ca.crt` and `SSL_CERT_FILE=/certs/ca.crt`, publishes `8001:8000`, depends on `mock-upstream` healthy.
- Create `justfile`:
  - `test-unit`: `go test -count=1 -v -race ./src/internal/... ./test/...`
  - `test-integration`: brings up `docker compose up --build -d`, tears down with `docker compose down -v` on `EXIT` trap, runs `go test -count=1 -v -race ./src/cmd/pover`.
  - `test`: runs `test-unit` then `test-integration`.
  - `up` / `down`: `docker compose up --build -d` / `docker compose down -v`.
- Create `src/cmd/pover/main_test.go`:
  - Waits for `pover` (`GET /status`), `apprise` (`GET /status`), and `mock-upstream` (`GET /_health`).
  - Runs differential tests sending identical `POST /notify` requests to both `pover` and `apprise`:
    - Doco-CD JSON payload (string `urls`, `title`, `body`, `type`).
    - Multiple URLs + Pushover options (`/phone/laptop?priority=high&sound=siren&url=...&url_title=...`).
    - Array `urls` format.
    - Upstream failure (`mock-upstream` returning `400`) -> both return `424`, and `pover` response leaks zero credentials.
    - Invalid requests (missing body, missing URLs, invalid type, invalid scheme) -> `400`, zero credentials leaked.
    - Compares the captured Pushover form fields sent by `pover` vs `apprise` (token, user, title, message, device, priority, sound, url, url_title).
  - Verifies `GET /status` returns `200`, `GET /docs` and `GET /openapi.json` return `200`, and `GET /details` returns `404`.

### 4. Docs, `AGENTS.md`, and CI

- Update `AGENTS.md`:
  - Reflect Huma v2 + Chi v5 + Ardan Labs layout and `/notify` + `/status` + `/docs` scope.
  - Incorporate the Go and testing conventions above.
  - Add an explicit **Review & PR Policy** section: never commit directly to or auto-merge into `main`; every feature or notification service must be an isolated, human-reviewable PR.
- Add `docs/roadmap.md` capturing all saved TODOs:
  - Future `/notify` capabilities: additional content types (`application/x-www-form-urlencoded`, `text/plain`, `text/markdown`, `text/html`), `X-Apprise-*` headers & query params, concurrent multi-target fan-out, retry with backoff (`5xx`/`429`), attachments / `multipart/form-data`.
  - Future notification services (one isolated PR each): `ntfy`, `Gotify`, `Email / SMTP` (with Mailpit in Compose), `Discord`, `Telegram`, `Slack`, Generic HTTP/JSON webhooks (`json://`, `xml://`, `form://`).
- Update `README.md` for the new layout, `just` commands, Huma `/docs`, and `/notify` scope.
- Update `.github/workflows/ci.yml`:
  - Keep `gofmt`, `go vet`, and `go test -race ./src/internal/... ./test/...`.
  - Add a Docker Compose integration job running `docker compose up --build -d` + `go test -count=1 -v -race ./src/cmd/pover` (with `if: always()` teardown).

---

## Verification Checklist

1. `gofmt -l .` produces no output.
2. `go vet ./...` passes cleanly.
3. `go test -count=1 -v -race ./src/internal/... ./test/...` passes cleanly.
4. `go test -c -o /dev/null ./src/cmd/pover` compiles cleanly (and run `just test-integration` if Docker is available; note clearly if Docker is not installed on this host).
5. Leave work committed cleanly on `feat/huma-foundation` (do **not** merge to `main`, and do **not** push or open a PR unless asked — or ask the user before pushing).
