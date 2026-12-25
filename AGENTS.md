# AGENTS.md

Guidance for AI coding agents working in this repository.

## Purpose

gonise replaces the Apprise API sidecar that runs beside Doco-CD on every Docker host
of the owner's homelab. Apprise's image uses about 134 MiB per host even with one
worker; gonise should do the same job in a few MiB.

## Requirements (set by the owner)

- **Own Go implementation.** Write each notification service ourselves. Do not build
  on third-party notification libraries; Shoutrrr was considered and rejected.
- **Apprise-compatible API.** Clients that speak the Apprise API, Doco-CD first, must
  work by changing only the API URL: same `POST /notify` request, status codes, and
  notify URL schemes (`pover://` for Pushover).
- **Start with Pushover.** The long-term aim is to support the services Apprise
  supports; add each one when it is needed, behind its Apprise URL scheme, in its own
  dedicated PR.
- **Small footprint.** A static binary on a `scratch` image, a few MiB of memory.
- **Distribution.** Its own GitHub repository; CI publishes a version-tagged image to
  GHCR, which the homelab pins and Renovate updates.
- **Calendar versioning.** Tags are `vYYYY.MM.DD`, with `.N` for another release on
  the same day; the image tag drops the `v`.
- **Homelab image rules.** Never use Alpine-based images, build stages included:
  use Debian, distroless, or scratch. Pin exact versions, never `latest`.

## Architecture & Scope

The codebase follows an Ardan Labs-style layout with **Huma v2** and **Chi v5**:

```text
src/
├── cmd/gonise/                       # Binary entrypoint, wiring, Compose differential tests
└── internal/
    ├── foundation/
    │   ├── httpserver/               # Huma API, Apprise APIError, graceful server, GET /status, Healthcheck
    │   └── logger/                   # envconfig-driven slog logger
    ├── notify/                       # Registry, Plugin/Target interfaces, Service, POST /notify handler
    └── plugins/
        ├── plugins.go                # Built-in plugin registration
        ├── plugintest/               # Shared plugin conformance test suite
        └── pushover/                 # Pushover plugin + wire-contract & conformance tests
test/
└── mockupstream/                     # Scratch HTTPS recording server + ephemeral CA for Compose tests
```

- **HTTP API surface:** `POST /notify`, `GET /status` (for the scratch container
  `healthcheck` subcommand), and Huma's `/docs` + `/openapi.json`.
- **Client contract:** Doco-CD v0.134.0 (`internal/notification/notification.go`) sends
  JSON `{"urls","title","body","type"}`, treats `200` and `204` as success, `424` as
  partial/failed delivery, and reads `error` or `message` from error bodies.
- **Credential safety:** Notify URLs carry credentials; never log them or return them
  in responses or error messages. Refer to URLs strictly by position (`url 0`).
- **Strict validation:** Reject unsupported schemes and unknown URL query parameters
  with `400` instead of silently ignoring them, so misconfigurations are visible.
- **Container healthcheck:** The `scratch` image has no shell or curl, so the binary
  provides a `healthcheck` subcommand that calls `GET /status`.
- **Dependencies:** Keep third-party dependencies minimal and clearly justified (Huma,
  Chi, envconfig, testify); never add third-party notification libraries.

## Go & Testing Conventions

- **Flat error handling:** Check specific sentinel or typed errors first
  (`if errors.Is(err, ...)` / `if errors.As(err, ...)`), followed by a separate
  generic `if err != nil` check. Avoid nesting `errors.Is` inside `if err != nil`.
- **Inline clarity:** Prefer inlining straightforward method logic rather than
  extracting tiny private helpers when inline flow is clearer.
- **Test naming & structure:**
  - Organize test cases into `happyPath` and `unhappyPath` subtests.
  - Always use `camelCase` for test names (e.g. `TestServiceNotify`, no underscores)
    and subtest names (e.g. `happyPath`, `unhappyPath`, `missingBody`, `invalidType` —
    no spaces or underscores).
  - Always use `t.Context()` in tests instead of `context.Background()`.
  - Use `github.com/stretchr/testify` (`assert` / `require`) and `net/http/httptest`.
  - Integration tests in `src/cmd/gonise/main_test.go` target the running Docker Compose
    stack directly instead of calling `Run()`.

## Adding a Service

1. Read Apprise's plugin for the service to match its URL scheme and parameters.
2. Implement `notify.Plugin` (`Name`, `Schemes`, `Parse`) and `notify.Target` (`Send`)
   in `src/internal/plugins/<service>/`, supporting functional options (`WithEndpoint`,
   `WithHTTPClient`) for testability.
3. Register the plugin in `src/internal/plugins/plugins.go`.
4. Run `plugintest.RunConformance` alongside service-specific wire-contract tests
   using `httptest`.
5. Add Apprise differential coverage in `src/cmd/gonise/main_test.go` (and extend
   `MOCK_HOSTS` / Compose services as needed).
6. Document the URL format in `README.md`.

## Review & PR Policy

- **Never commit directly to or auto-merge into `main`.**
- Every change must go through a pull request and be reviewed by a human before merge.
- Every PR must be small, focused, isolated, and human-reviewable — implement each
  future notification service or feature in its own dedicated PR.

## Checks

```bash
gofmt -l .
go vet ./...
go test -count=1 -v -race ./src/internal/... ./test/...
just test-integration
```
