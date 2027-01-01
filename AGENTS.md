# AGENTS.md

styr is a Go program with an embedded, build-free web UI. Standard library only.

## Build and test

```sh
go vet ./... && go test ./...
CGO_ENABLED=0 go build -o styr .
for f in internal/server/web/*.js; do node --check --input-type=module < "$f"; done
```

## Layout

- `internal/gitx` calls the git command line
- `internal/guard` private terms, scanning, hooks
- `internal/project` tasks, docs, changelog, scaffolding
- `internal/agent` runners, isolated runs, suggestions, usage and shifts
- `internal/box` runs agents' shell commands in Podman containers
- `internal/supply` SBOM, audit, fact sheet
- `internal/server` local HTTP API and `web/`

## Rules

- No third-party dependencies without a clear reason.
- Never insert repository content into the page as HTML.
- Term values must not appear in output, logs or API responses.
- Never run git in a worktree an agent touched without the `.git` file check.
