# AGENTS.md

Instructions for coding agents working on {{NAME}}.

## Project overview

What this project does and where the important code lives.

## Build and test

```sh
# exact commands to build, lint and test
```

Nothing gets installed on the host: no `node_modules`, no virtualenvs, no global
packages. Installs, builds and tests run in Podman, and dependencies go in a
volume. For a Node project that looks like this:

```sh
podman run --rm -v "$PWD":/work:Z -v "$(basename "$PWD")-deps":/work/node_modules \
  -w /work docker.io/library/node:24 npm ci
```

## Conventions

- Keep changes small and focused.
- Add a line under `[Unreleased]` in CHANGELOG.md for user-visible changes.
- Tasks live in `backlog/tasks/` as Markdown. Update their status and checklists as you go.

## Security

- Never write secrets or personal data into the repository.
- `styr guard check` must pass before every commit. Do not bypass the hooks.
