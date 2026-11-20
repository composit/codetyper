set shell := ["bash", "-euo", "pipefail", "-c"]

module := "git.sr.ht/~mr_mattr/codetyper"
version_pkg := module / "internal/version"

_default:
    @just --list

# Format Go source files
format:
    fd -e go | xargs go tool gofumpt -w
    fd -e go | xargs go tool goimports -w -local {{ module }}

# Run unit tests with race detection
test *FLAGS:
    go test -race {{ FLAGS }} ./...

# Run integration tests (need podman, a built project image and a Claude token)
test-integration *FLAGS:
    go test -race -tags integrationTest {{ FLAGS }} ./...

# Run linters against the repo-vendored .golangci.yml (CI uses the same copy).
# Locally, fail if that copy has drifted from your global config so the two stay
# in sync; skip the drift check where the global config is absent (e.g. CI).
lint:
    #!/usr/bin/env bash
    set -euo pipefail
    global="$HOME/.config/golangci-lint/golangci-lint.yml"
    if [ -f "$global" ] && ! diff -q "$global" .golangci.yml >/dev/null; then
        echo "error: .golangci.yml has drifted from $global" >&2
        echo "  reconcile them (e.g. cp \"$global\" .golangci.yml) and commit the update." >&2
        exit 1
    fi
    go tool golangci-lint run --config .golangci.yml --timeout 5m
    go tool nilaway ./...

# Build a static codetyper binary into build/
build:
    mkdir -p build
    v="$(git describe --tags --match 'v*' --always --dirty)"; \
    bt="$(date -u +%FT%TZ)"; \
    CGO_ENABLED=0 go build -ldflags "-X {{ version_pkg }}.Version=$v -X {{ version_pkg }}.BuildTime=$bt" -o build/codetyper ./cmd/codetyper

# Install codetyper into GOBIN
install:
    v="$(git describe --tags --match 'v*' --always --dirty)"; \
    bt="$(date -u +%FT%TZ)"; \
    CGO_ENABLED=0 go install -ldflags "-X {{ version_pkg }}.Version=$v -X {{ version_pkg }}.BuildTime=$bt" ./cmd/codetyper
