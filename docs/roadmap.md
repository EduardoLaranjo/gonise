# Roadmap

Tracked follow-ups for `gonise`. Each item should be implemented in its own focused,
isolated pull request with unit tests, plugin conformance tests (where applicable),
and Apprise differential coverage.

## Future `/notify` Capabilities

- **Additional request content types:** Support `application/x-www-form-urlencoded`,
  `text/plain`, `text/markdown`, and `text/html` alongside JSON.
- **`X-Apprise-*` headers & query parameters:** Support Apprise API header and query
  overrides (e.g. `X-Apprise-Log-Level`, format/type parameters).
- **Concurrent multi-target fan-out:** Deliver to multiple target URLs concurrently
  with bounded parallelism and deterministic result ordering.
- **Retry with backoff:** Retry transient upstream failures (`5xx` and `429`) with
  context-aware exponential backoff and jitter.
- **Attachments / `multipart/form-data`:** Accept file attachments and forward them
  to plugins that support attachments.

## Future Notification Services (One Isolated PR Each)

- **`ntfy`** (`ntfy://`, `ntfys://`)
- **`Gotify`** (`gotify://`, `gotifys://`)
- **`Email / SMTP`** (`mailto://`, `mailtos://`) — with Mailpit in Docker Compose for integration testing
- **`Discord`** (`discord://`)
- **`Telegram`** (`tgram://`)
- **`Slack`** (`slack://`)
- **Generic HTTP/JSON webhooks** (`json://`, `xml://`, `form://`)
