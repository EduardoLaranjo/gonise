# gonise

A small server for the [Apprise API](https://github.com/caronc/apprise-api)'s
stateless `POST /notify`, enough for clients such as
[Doco-CD](https://github.com/kimdre/doco-cd). It sends to Pushover. It is a single
static binary on a `scratch` image, using about 10 MiB of memory where Apprise uses
over 100.

It is not affiliated with Apprise and supports only what is listed here.

## API

- `POST /notify` — send a stateless notification
- `GET /status` — health check (`200` healthy, `417` degraded); called by `gonise healthcheck`
- `GET /docs` and `GET /openapi.json` — interactive OpenAPI documentation (powered by Huma v2)

### `POST /notify`

Send a JSON body:

```json
{"urls": "pover://USER_KEY@APP_TOKEN", "title": "Deployed", "body": "stack: web", "type": "success"}
```

- `urls`: one or more notify URLs, either as a string (comma- or whitespace-delimited)
  or a JSON array of strings. Optional if `APPRISE_STATELESS_URLS` is set.
- `body`: required. `title` is optional.
- `type`: `info` (default), `success`, `warning`, or `failure`.
- `format`: optional; `text`, `markdown`, or `html`.

Fields can also be provided via `X-Apprise-*` headers (`X-Apprise-Title`,
`X-Apprise-Type`, `X-Apprise-Format`, `X-Apprise-Log-Level`) or query parameters
(`urls`, `title`, `body`, `type`, `format`) with Apprise precedence:
payload body > `X-Apprise-*` header > query parameter. `X-Apprise-Log-Level`
controls response `details` verbosity (`trace`, `debug`, `info`, `warning`,
`error`, `critical`).

Responses are JSON. `200` means every URL was delivered, `400` a bad request,
`424` that at least one delivery failed. Error responses include an `error` field
and name URLs strictly by position (`url 0`), never by content, because URLs carry
credentials.

## Pushover URLs

```text
pover://USER_KEY@APP_TOKEN[/DEVICE...][?priority=&sound=&url=&url_title=]
```

- `priority`: `low`, `moderate`, `normal`, `high`, or `-2` to `1`. Emergency priority
  is not supported.
- Titles over 250 characters and messages over 1024 are cut, ending with `…`.

## Configuration

- `PORT`: listen port, default `8000`.
- `GONISE_LISTEN`: full listen address (overrides `PORT`), e.g. `:8000`.
- `APPRISE_STATELESS_URLS`: default notify URLs used when `urls` is omitted from `POST /notify`.
- `LOG_LEVEL`: `debug`, `info` (default), `warn`, or `error`.
- `LOG_FORMAT`: `json` (default) or `text`.

## Development & Testing

```text
src/
├── cmd/gonise/             # Entrypoint & Docker Compose Apprise differential tests
└── internal/
    ├── foundation/         # Huma/Chi HTTP server, status endpoint, slog logger
    ├── notify/             # Registry, Plugin/Target interfaces, Service, POST /notify
    └── plugins/            # Built-in plugins + shared plugintest conformance suite
test/
└── mockupstream/           # Scratch HTTPS recording server + ephemeral CA for Compose tests
```

Common commands (via `just`):

- `just test-unit` — run unit and plugin conformance tests (`go test -count=1 -v -race ./src/internal/... ./test/...`)
- `just test-integration` — start Docker Compose (`gonise`, `caronc/apprise:v2.4.0`, `mock-upstream`) and run black-box differential tests (`./src/cmd/gonise`)
- `just test` — run both unit and integration suites
- `just up` / `just down` — start or stop the local Docker Compose test stack

See [docs/roadmap.md](docs/roadmap.md) for planned `/notify` capabilities and future notification services.

## Releasing

Versions are calendar dates. Push a `vYYYY.MM.DD` tag, or `vYYYY.MM.DD.N` for another
release on the same day; CI tests, then publishes `ghcr.io/<owner>/gonise:YYYY.MM.DD`.
