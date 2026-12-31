# Changelog

## [Unreleased]

## [0.3.0] - 2026-12-31

### Added

- Edit a task in the dashboard: title, text, checklist, priority, labels and what it waits for. New tasks get the same fields.
- The installer shows the version under the logo, and stops if you already have the newest one.

### Fixed

- Changing a field that Backlog.md wrote over several lines no longer leaves the old lines behind.
- Error messages no longer cover the buttons in a drawer.
- Task ids and checklist counts no longer run together on the board.

## [0.2.1] - 2026-12-31

### Fixed

- An open dashboard follows agent runs that another styr starts, merges or discards, without a restart.
- Projects that keep their git hooks in the repository no longer get styr's hooks written into those files. They live in `.git` and call the project's own. Run `styr guard install` once to clean up after 0.2.0.

## [0.2.0] - 2026-12-31

### Added

- Run `styr` anywhere, even in an empty folder: type a name and a purpose and the project is started.
- A setup agent writes the plan, the docs and the first tasks while they show up live in the dashboard.
- "Up next" on the overview, with a button that hands a task to an agent.
- The No-Hassle License (0BSD underneath).

### Changed

- The dashboard wears the logo's colours, light and dark.
- Sections and cards stay out of the way until there is something in them.

### Fixed

- The installer works without the GitHub CLI and finds pre-releases.
- Go 1.21 and later can fetch the right toolchain when building from source.

## [0.1.0] - 2026-12-31

### Added

- Dashboard, commit guard, agent runs with review, SBOM, audit and fact sheet.
