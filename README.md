# styr

![logo-banner](./assets/styr-logo-banner.webp)

**No hassle. That's the whole point.** Run `styr`, say what your project is, go build your thing.
No account, no config to write, and it only adds what's missing.

Self-configuring configuration files (not really, an agent writes them based on your intents, laid out while you're steering).
No special environment variables that we made up for this project specifically. It's all dynamic, just like your project idea.

*(Okay, we actually did make up some environment variables, but that was before the idea of self-configuring configuration files. This project is dynamic too, and the important part is that you didn't even need to know there were any variables to begin with.)*

![styr overview](./assets/overview.webp)

And that's not just a pretty picture, it actually does that:

![Typing a name and a purpose, the plan and tasks appearing, and an open question getting an answer](./assets/demo.webp)

*(Demo agent, so it fits in a few seconds. The real Claude needed about a minute. Go get some tea.)*

> [sty:r]; Norwegian meaning steering, order, and control. Also often a word that means a hassle, more than just a minor inconvenience
> The latter meaning is applied to this project as it aims to eliminate the hassle of being a manager and being nagged on by ridiculously fast and annoyingly patient agents.

A local dashboard and commit guard for projects that people and coding agents
work on together, as in the default way of doing software development and has been for at least 6 months (and that's rather generous). It's a single static binary, no database, no dependencies beyond git *(as in what are you really doing using this software and then realize you need to install git first)*.

## Start

```sh
curl -fsSL https://raw.githubusercontent.com/pynezz/styr/main/install.sh | bash
cd your-project        # new, existing or completely empty
styr                   # asks what your project is, then opens the dashboard
```

The first line updates styr too. Already on the newest version? It says so and leaves.

Give it a name and a purpose. styr adds the files that are missing, installs the
commit guard and makes a first commit. Then your own Claude Code or Codex writes
the plan and the first tasks while you watch them show up. No agent? Pick
"nobody" and you just get the files. Run it in your home folder and the project
gets a folder of its own.

There is always something you forgot to mention. The agent makes a guess, writes
it down under "Open questions" in `PLAN.md` and moves on. You find those on the
front page with the guess filled in. Pick the ones you care about, fix what it got
wrong, and an agent works your answers into the plan and the tasks. The rest can
wait. Forever, if you like.

Allergic to browsers? `styr init` does the file part and nothing else.

## What it reads and writes

Your repository is the database.

| What | Where |
|---|---|
| Agent instructions | `AGENTS.md` (`CLAUDE.md` imports it) |
| Tasks | `backlog/tasks/*.md`, the [Backlog.md](https://github.com/MrLesk/Backlog.md) format |
| Changelog | `CHANGELOG.md`, [Keep a Changelog](https://keepachangelog.com) |
| Plans, decisions, docs | any Markdown; checklists become progress bars |
| Private terms | `.git/styr/private-terms.json`, or `~/.config/styr/` for all projects |
| Run logs | `.git/styr/runs/` |
| Suggestions | `.git/styr/ideas/` |

## Private terms

```sh
styr guard add -label client      # asks for the term, input hidden
styr guard check --all
```

Hooks check staged content, file names, commit messages, and everything about to
be pushed. A blocked commit offers **allow** (line or file), **mask**
(`[private:label]`), **remove** or **remove line**. Values in git-ignored
`.env*` files are guarded automatically: everything in `.env.private`, and keys
that look secret elsewhere. A few well known token formats are built in.

There is no standard file for private terms. They live under `.git/` because
nothing there can be committed, so no ignore rule has to be right.

Limits: hooks are local and `git commit --no-verify` skips them (the pre-push
hook is the second net, and it can be skipped too). Matching is textual: it does
not see into images, archives or encoded values. It is not a replacement for a
secret scanner such as gitleaks in CI.

## Agents

`task`, `research`, `verify-docs`, `write-docs`, `security-audit` and a
`coordinator` that proposes the next jobs. Each run gets its own git worktree and
branch. You read the diff, then merge or discard.

Several at once is fine. styr says which finished runs clash with your branch or
with each other before you merge anything, and it sorts out the changelog, which
everybody wants to write in. Want fewer clashes? Small jobs, different files.

They clash anyway? Press **Redo on main**. styr puts the work on top of what you
have now, and an agent sorts out only the parts that do not fit. You read the
diff again, and the first attempt stays around until you merge the second.

The one exception is the setup: the run that starts a project, and the one that
works in your answers to its questions. Those go in by themselves, but only if all
they did was write `README.md`, `AGENTS.md`, `PLAN.md`, `CHANGELOG.md`,
`SECURITY.md` or task files. If they touched anything else, they wait for you like
the rest.

- Runners: `claude` and `codex` if installed, plus your own in
  `~/.config/styr/runners.json`:
  `{"local": {"name": "My agent", "command": ["my-agent", "--stdin"]}}`
  (the prompt arrives on stdin). Add `"usage": ["some-command"]` if something can
  print `{"limits": [{"kind": "session", "percent": 50, "resets_at": 1798859400}]}`,
  and it can have some autonomy too.
- With Claude Code, repository settings and hooks are not loaded, file access is
  limited to the worktree, and shell commands are off unless you allow them.
- With Codex, styr sets `--sandbox read-only` or `workspace-write` and keeps the
  network off. Your login is used, but your Codex settings, servers and apps stay
  out of it, and so do the repository's. That goes for your default model too, so
  fill in the model field if you care which one you get.
- A custom runner gets **no** sandbox from styr. Run it in a container if you do
  not trust it.

### Brainstorming

Got an idea? Press **Make a suggestion**. An agent checks what it takes. If
something has to change, another agent gets on with it and you review that like
any other run. If it is just good to know ("everybody who uses this is on a slow
phone"), the next agent that changes something gets to hear it. Once. They listen
the first time.

Out of ideas? Press **Ask for a suggestion** and an agent comes up with one. You
accept it, let it wait, or refuse it. Refused ones don't come back.

### Autonomy

It is 23:00, half of your Claude usage is left and it starts over at midnight.
What a waste. Open **Autonomy**, pick how much of what is left you want to hand
over, and go to bed. A coordinator finds the jobs, up to three agents do them, and
in the morning there is a pile of things to review. (You didn't think you'd get out
of that, did you?)

- It stops when your usage reaches the level you picked, or when the plan starts
  over, whichever comes first. What you use yourself in the meantime counts too.
- The numbers come in once a minute, and more often towards the end, so it can end
  up a little over. If you have paid extra usage turned on, it stops at 95% to stay
  well clear of that.
- It also stops if your week gets to 95%, if three jobs in a row fail, or if there
  is nothing useful left to do. It is told not to invent work.
- Nothing goes in without you. Half finished work waits for review too, and says so.
- styr has to keep running. Close it and everybody goes home.

The numbers come from asking Claude Code for `/usage`, which is free and uses its
own login. styr never sees that. Codex doesn't have this yet.

### The cheapest one that can do it

You don't need the big model to fix a typo. Whoever finds a job also says how hard
it is, and that picks the model:

| Level | For | Claude Code |
|---|---|---|
| light | small, well described, easy to check | `haiku` |
| normal | most things | `sonnet` |
| heavy | hard to get right, or easy to get wrong without anybody noticing | `opus` |

The coordinator sets the level of the jobs it finds, and the agent that checks a
suggestion does the same. Jobs you write yourself are normal and security audits
are heavy, unless you say otherwise. If the tests fail and you have an agent fix
it, that one is a level up. So turn on the tests below: then styr can afford to
start cheap.

Press **Models** on the Agents page to change what a level means, and to see how
each model has been doing in your project. It ends up in
`~/.config/styr/models.json`. A model you fill in for a job always wins. Codex uses
its own default until you fill in something else. Your own runners get `STYR_LEVEL`
and `STYR_MODEL` and can do with them what they like.

### Tests before anything goes in

Two changes can fit together line by line and still break each other. Press
**Test before merging** on the Agents page and say how your project is tested
(styr has a guess ready). From then on, merging a run puts it together with your
branch in a separate copy, runs the tests there in a Podman container, and only
lets it in if they pass. If they don't, you see why, and you can have an agent
fix it or merge it anyway. It's your project.

How to test is stored in `.git/styr/tests.json`, so no branch and no agent can
change it. Every test starts from scratch, without anything left from the last
one, so let it install what it needs. Ten minutes is the limit.

### Your machine is not a node_modules folder

Agents love installing things. They can do that somewhere else. When you allow
shell commands, every one of them runs in a throwaway
[Podman](https://podman.io) container (so that's one thing you need to have
installed, but only for this). `node_modules`, `.venv` and Composer's `vendor`
go in volumes, and those are gone when the run is over. If something ends up in
the worktree anyway, styr throws it out before you see the diff. Dependencies
you committed yourself are left alone.

New projects get this written into `AGENTS.md` from the start, so the agents you
run without styr know about it too. They are only told, though. styr can't stop
what it didn't start.

You pick how much a job gets:

| In the dashboard | `styr run` | |
|---|---|---|
| No shell commands | | reads and edits files, that's it |
| Commands in Podman, no network | `-commands` | fine for projects without dependencies |
| Commands in Podman, may download packages | `-network` | can install things |

The container sees the run's own copy of the project and nothing else of yours.
With the network on it can talk to anyone though, so a nasty package could send
your code somewhere. Images come from the big public registries, not from your
own machine. It can't install system packages or build a `Containerfile`, so
pick an image that has what you need.

## Supply chain

`styr sbom` writes CycloneDX 1.7 from `go.mod`, `package-lock.json`,
`requirements*.txt`, `uv.lock`, `poetry.lock` and `Cargo.lock`, and marks itself
incomplete when it knows of a gap. It is unsigned and has no licences for
ecosystems whose lock files do not record them. `styr facts` writes a technical
fact sheet. `styr audit` runs local checks; `-vulns` also asks osv.dev, which
sends your dependency names and versions there.

## Security of the dashboard

Loopback only, a random token per start, `Host` and `Origin` checks, a strict
CSP, and private term values are never sent to the browser. For a remote machine
use `ssh -L 4173:127.0.0.1:4173 host`.

## Develop

```sh
go test ./...
git tag v0.1.0 && git push origin v0.1.0   # builds and publishes a release
```

## License

[The No-Hassle License](./LICENSE). Do what you want with it. Don't bring any hassle. Unless you're paying for it.
