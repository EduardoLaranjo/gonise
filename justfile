set shell := ["bash", "-euo", "pipefail", "-c"]

# Run unit and plugin conformance tests (no Docker required).
test-unit:
    go test -count=1 -v -race ./src/internal/... ./test/...

# Run black-box Docker Compose and Apprise differential tests.
test-integration:
    #!/usr/bin/env bash
    set -euo pipefail
    trap 'docker compose down -v' EXIT
    docker compose up --build -d
    go test -tags=integration -count=1 -v -race ./src/cmd/gonise

# Run all unit and integration tests.
test: test-unit test-integration

# Start the local Docker Compose stack (gonise, apprise, mock-upstream).
up:
    docker compose up --build -d

# Stop and remove the local Docker Compose stack and volumes.
down:
    docker compose down -v
