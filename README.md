# Git Frontend

A TUI-based git operations center built in Go with a server-client architecture. Combines multi-repo project management, an embedded Claude Code agent orchestrator with smart LLM routing, and Jira and beads integration into a single terminal interface.

## Quick Start

```bash
make build && make install

# Start the TUI. Auto-spawns a local daemon on the default unix socket
# if one isn't already running, and opens the project from
# ~/.config/singularity/projects.json that owns the current directory
# (falling back to the first configured project).
singularity

# Open a specific project
singularity --project pbd

# Connect to an explicit endpoint
singularity --server unix:///home/me/.config/singularity/daemon.sock
singularity --server http://rack:8420
```

## Daemon

Singularity runs as a long-lived daemon (`singularityd`) that owns the
agent engine, project loader, and all git state. The TUI is a thin
client over HTTP+WebSocket.

```bash
# Run the daemon in the foreground (systemd / debug)
singularity daemon

# Detach into background — exits 0 once the socket is listening
singularity daemon --detach

# Status: PID, socket, uptime, API health
singularity daemon status

# Graceful shutdown (SIGTERM, then SIGKILL after 10s)
singularity daemon stop

# One-time setup: write a token + config template
singularity daemon init
```

**Default socket**: `$XDG_CONFIG_HOME/singularity/daemon.sock` on Linux,
`~/Library/Application Support/singularity/daemon.sock` on macOS. Override
the whole state directory with `SINGULARITY_HOME=/custom/path`.

**Listen overrides**: `singularity daemon --listen tcp://0.0.0.0:8420`
binds TCP instead of a unix socket. See
[docs/design/DAEMON-LIFECYCLE.md](docs/design/DAEMON-LIFECYCLE.md).

See `singularity project init` / `singularity project generate-config <dir>`
for the project config helpers (previously `--init` / `--generate-config-from-dir`).

## Core Features

### Agent Orchestrator

An embedded Claude Code agent pool that manages up to 10 concurrent subprocesses from within the TUI. Each agent runs in its own git worktree for full isolation — changes are merged back on completion, so agents never step on each other or your working tree.

- **Structured JSON streaming** — live output with tool calls, results, and cost tracking
- **Follow-up messaging** — send additional instructions to running agents via stdin
- **Worktree isolation** — each agent gets a disposable worktree, auto-merged on success
- **Timeout enforcement** — kill runaway agents after a configurable duration
- **Cross-repo context injection** — in project mode, agents receive context files from all repos in the project so they understand the full system
- **Backends** — claude (stream-json), pi (RPC), or herdr: interactive claude in a [herdr core](cmd/singl/prime.md) (`hc`) terminal that you can attach to and steer mid-turn, for Max-plan auth (needs `hc` or `herdr-core` and `claude` on the daemon's PATH; override the binary with `ai.herdr_binary`)

The agent view (`F5`) provides a split-pane console: agent list on the left, live streaming output on the right.

### Smart LLM Router

Before launching an agent, the router classifies the user's prompt using Sonnet to determine the optimal model and effort level:

| Classification | Model | Use Case |
|----------------|-------|----------|
| Planning | Opus | Architecture, design, tradeoff analysis, investigation |
| Implementation | Sonnet | Code changes, bug fixes, refactoring, feature work |

The classifier also assigns an effort level (low/medium/high) based on task complexity, which is passed to the agent as context. This means simple fixes don't burn expensive tokens on deep reasoning, while complex architectural decisions get the full weight of Opus.

### Git Project Manager

Project mode is the default: on startup the TUI asks the daemon for the
projects in `~/.config/singularity/projects.json` and opens one — the project
owning the current working directory, or the first configured project when the
cwd sits outside all of them. `--project <key>` pins a specific one, `--repo
<path>` opts out into single-repo mode, and `<` / `>` switch projects at
runtime. With no project config at all, the TUI falls back to the repo at the
current directory.

Project mode manages multiple repositories as a single unit. A cross-repo dashboard aggregates branch status, dirty state, and sync health across all repos.

**Workflows** coordinate operations across repos simultaneously:
- **Multi-repo worktrees** — create matching feature branches across all project repos in one action
- **Cross-repo push** — push the same branch across multiple repos
- **Coordinated MR/PR creation** — create merge requests across repos with shared context
- **Branch comparison** — compare a feature branch across all repos, with squash merge detection that compares tree content instead of commit SHAs

Project config is generated automatically by scanning a directory:

```bash
singularity project generate-config ~/code/my-org
singularity project init  # scan current directory
```

### Jira Integration

A built-in Jira client (`g,j` in the TUI) connects to Jira Cloud or Server/Data Center for issue browsing without leaving the terminal.

- **JQL search** — run arbitrary queries from the TUI
- **Issue browser** — view summaries, descriptions, status, priority, assignees, labels, and sprint info
- **Dual auth** — email + API token for Cloud, PAT for Server/Data Center
- **REST API v2/v3** — supports both Jira API versions

### Beads Integration

[beads](https://github.com/steveyegge/beads) (`bd`) is an issue tracker for coding agents, kept in a repository's `.beads/`. Singularity uses it automatically wherever it finds it. No setting turns it on.

- **Per project** — a project's beads are the `.beads` of its root directory if there is one, else the `.beads` of each of its repos (each issue then names its repo). A worktree always means its main repository. Each project is `ready`, `not_initialized` or `not_installed`, as shown by `singl beads status`, `singl project status|info` and `singl prime`
- **CLI** — `singl beads list|ready|show|create|update|close|comment|dep|status|install|init`, addressed with `--project <handle>` or `--repo <path>`
- **Issue-driven work** — `singl flow start --bead <id>` and `singl queue add --bead <id>` build the task from the issue and set it in progress. The daemon closes it with the commit hash once the work is accepted and committed, or comments on it and leaves it open if the work ends any other way, made no new commit, or bd refuses the close. A blocked bead is refused at start
- **Agents** — agents spawned for flows and queued tasks in a ready repository are told about beads and get `BEADS_DIR` set when one workspace is the right one (the bead's, the only one, or that of the repository they work in)
- **TUI view** — the selected project's issues, with ready ones marked, a detail pane and an open/ready/all filter (`g,i`; also `F9` in repo mode or `F10` in project mode when ready). `v` opens the [beads viewer](https://github.com/Dicklesworthstone/beads_viewer) (`bv`)
- **Nothing is installed unasked** — `singl beads install [--viewer]` and `singl beads init` print a plan, and `--run` executes it. The TUI asks for confirmation and shows the exact command

### Daemon / TUI Architecture

Singularity is split into a long-lived daemon (`singularity daemon`) that
owns all git, engine, and project state, and a thin bubbletea TUI client
(`singularity`) that talks to the daemon over HTTP + WebSocket. The TUI
auto-spawns a daemon on the default unix socket when one isn't running.

| Invocation | Description |
|------------|-------------|
| `singularity` | TUI; auto-spawns a local daemon on the default unix socket if needed. Opens project mode from `projects.json` |
| `singularity --server unix:///path/to/sock` | TUI against an explicit unix-socket endpoint |
| `singularity --server http://host:port` | TUI against a TCP daemon (requires `SINGULARITY_TOKEN` or `~/.config/singularity/token`) |
| `singularity --project <key>` | TUI opened on a specific project from `projects.json` |
| `singularity --repo <path>` | TUI with a single-repo override (skips project mode) |
| `singularity daemon` | Run the daemon in the foreground (systemd, debug) |
| `singularity daemon --listen tcp://host:port` | Run the daemon bound to TCP (requires a token from `daemon init`) |

The daemon exposes a full REST + WebSocket API for repo operations, branch
management, commit message generation, MR creation, project coordination,
and agent orchestration. The WebSocket channel pushes real-time events
(branch updates, pipeline status, agent output) to connected clients. TCP
mode requires bearer-token authentication — generate the token with
`singularity daemon init`. Unix-socket mode uses filesystem permissions
(0600) and skips token auth.

## Views

### Repo Mode (F1–F6)

| View | Key | Description |
|------|-----|-------------|
| Overview | `F1` | Repo health: recent commits, stash/worktree counts, sync status |
| Branches | `F2` | Branch list with filtering, checkout, comparison, deletion |
| Commit | `F3` | Staging area with AI-powered commit message generation |
| Log | `F4` | Scrollable commit log with author/message filtering |
| Agents | `F5` | Split-pane agent console with live streaming output |
| Config | `F6` | Settings management |
| Beads | `F9` / `g,i` | Beads issues of the repo; has the F-key only when beads are ready |

**Git operations submenu** (press `g`):

| View | Key | Description |
|------|-----|-------------|
| Sync | `g,s` | Push, pull, fetch, rebase, force-push |
| Branch Compare | `g,b` | Two-branch comparison with squash merge detection |
| Stashes | `g,t` | Stash management: list, apply, pop, drop, create |
| Rebase | `g,r` | Interactive rebase: pick, reword, squash, fixup, drop |
| Worktrees | `g,w` | Worktree manager: create, remove, lock, unlock |
| Pipeline | `g,p` | CI/CD status for GitHub Actions and GitLab CI |
| Create PR | `g,c` | MR/PR creation with forge auto-detection |
| Jira | `g,j` | Jira issue browser |
| Beads | `g,i` | Beads issues, install and initialise |

### Project Mode (F1–F3)

| View | Key | Description |
|------|-----|-------------|
| Project | `F1` | Cross-repo dashboard with expandable branch tree |
| Workflows | `F2` | Feature workflows: multi-repo worktrees, push, MR, agents |
| Agents | `F3` | Agent console with cross-repo context injection |
| Beads | `F10` / `g,i` | The selected project's beads issues; has the F-key only when beads are ready |

## Navigation

- `F1`–`F6` — primary views
- `g` — git operations submenu
- `Tab` / `Shift+Tab` — cycle views
- `[` / `]` — cycle repos in project mode
- `<` / `>` — switch projects (when more than one is configured)
- `/` — search/filter in list views
- `?` — help overlay
- `Esc` — back/cancel

All keybindings are configurable via `~/.config/singularity/keybinds.json`.

## Configuration

### App Config (`~/.config/singularity/config.json`)

```json
{
  "theme": { "style": "dark", "accent_color": "220" },
  "git": { "default_branch": "main", "auto_fetch": true, "fetch_interval": 60 },
  "forge": { "default_host": "github.com" },
  "ai": { "provider": "claude", "commit_style": "conventional" },
  "jira": { "enabled": false, "base_url": "https://company.atlassian.net" }
}
```

### Keybindings (`~/.config/singularity/keybinds.json`)

```json
{
  "global": { "quit": "ctrl+q" },
  "views": {
    "branches": { "checkout": "enter", "delete": "d" }
  }
}
```

### Projects (`~/.config/singularity/projects.json`)

```json
{
  "projects": {
    "my-project": {
      "name": "My Project",
      "repos": [
        { "name": "frontend", "path": "~/code/frontend", "default_branch": "main" },
        { "name": "backend", "path": "~/code/backend", "default_branch": "main" }
      ],
      "context_files": ["README.md", "docs/architecture.md"]
    }
  }
}
```

Generate a project config by scanning a directory:

```bash
# Scan and print config to stdout (pipe-friendly)
singularity project generate-config ~/code/my-org

# Scan current directory and add to projects config
singularity project init
```

## API

The server exposes a REST + WebSocket API. See **[Architecture](docs/architecture.md)** for endpoint reference.


## Build

```bash
make build    # Compile to build/singularity
make install  # Install to GOPATH/bin
make test     # Run tests
make fmt      # Format code
make tidy     # go mod tidy
make clean    # Remove build artifacts
```

## Tech Stack

- **Language**: Go 1.24
- **TUI**: [Bubbletea](https://github.com/charmbracelet/bubbletea) — Elm-inspired model-view-update
- **Components**: [Bubbles](https://github.com/charmbracelet/bubbles)
- **Styling**: [Lipgloss](https://github.com/charmbracelet/lipgloss)
- **WebSocket**: [gorilla/websocket](https://github.com/gorilla/websocket)
- **Git**: Native `git` CLI wrapper (no libgit2)
- **Forge**: `gh` and `glab` CLI integration
- **Agents**: Claude Code subprocess management

See [tech-decision.md](docs/tech-decision.md) for why Go over Rust.

---

_Made with care by Tane & Asina_
