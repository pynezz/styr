# Changelog

## [Unreleased]

### Added

- What the plan leaves open shows up on the overview as questions with the assumed answer filled in. Pick the ones you want to settle, and an agent finishes the setup with your answers.
- Brainstorming: make a suggestion and an agent finds out if something has to change, and gets that done, or if the next agent just needs to know. Or ask an agent for a suggestion, and accept it, let it wait or refuse it.
- Autonomy: hand over a part of what is left of your Claude usage, and agents work on the project until that is used up or your plan starts over. Everything they make waits for your review.
- Every job gets the cheapest model that can do it. The one who finds the job says how hard it is: light, normal or heavy. If the tests fail, the next try is one level up. "Models" on the Agents page shows how each one does in your project and lets you pick others. `styr run` has `-level`.
- A status bar at the bottom that shows how much of your plan is used and when it starts over.
- A slider in the top right corner for a light, semi-dark or dark look. Until you touch it, it follows your system.
- The boxes on the overview open a list of what they counted, and the project name takes you back to the overview.

### Changed

- Claude Code jobs no longer run on your own default model, but on the one for their level. Fill in a model to decide for yourself, or leave a level empty under "Models" to get your default back.
- A new look: fjord colours, sections along the top, and your tasks as a course with a star for how far you are.
- The form for a job starts with the agent you used last.

### Fixed

- Private terms in what the coordinator proposes are masked, like everywhere else.

## [0.5.1] - 2027-01-01

### Changed

- Codex jobs no longer use your own Codex settings, servers and connected apps. Pick a model in the form if you do not want Codex's default.

### Fixed

- A repository could start programs on your machine through its own Codex settings. Those are no longer loaded, and Codex no longer puts your projects on its list of trusted ones when styr runs it.
- Downloads in Alpine images work with a VPN on.

## [0.5.0] - 2026-12-31

### Added

- Agents can install what a job needs without installing it on your machine. Allow package downloads, and `node_modules` and friends go in a Podman volume that is gone when the run is over.
- New projects tell every agent from the start that installs, builds and tests belong in Podman.
- Test before merging: give styr an image and a command, and a run only goes in if they pass with your branch and the run put together. If they don't, an agent can have a go at fixing it. Needs Podman.

### Changed

- Shell commands from agents run in Podman containers. That needs Podman, and no longer bubblewrap and socat.
- Codex runs without a network, also if your own Codex settings turn it on.
- Dependencies that an agent leaves in its worktree are removed before you see the diff. The ones you have committed stay.

### Fixed

- The page of a run no longer says "null" above the log for no reason.

## [0.4.0] - 2026-12-31

### Added

- See trouble before you press Merge: a finished run says if it clashes with your branch or with another run, and in which files. Needs git 2.38 or newer.
- "Redo on main" for a run that clashes: styr puts the work on top of your branch, an agent sorts out the parts that do not fit, and you review it like any other run.
- The coordinator knows what is already under way, and says which files each job it proposes will touch, so the jobs stay out of each other's way.

### Fixed

- Agents no longer fight over the changelog. styr puts each line under `[Unreleased]` when you merge, also if you made a release while the agent was working.
- Two tasks with the same number, which is what you get when two branches each add one, no longer means that you change the wrong one. styr points them out and gives one a new number.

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
