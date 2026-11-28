# singl — orchestration primer

`singl` is a binary CLI, not an MCP server. It talks to the **singularity daemon**
(`singularityd`) over a unix socket or HTTP; the daemon owns all git state, the
project registry, and the agent pool. You are the main agent: you delegate work by
creating a workflow (one branch, one worktree per repo in the project), spawning
subagents on those worktrees, then steering them — all through `singl`.

## Mental model

```
project   set of related repos, configured in ~/.config/singularity/projects.json
  └─ workflow    one feature branch, one worktree per repo — created for ALL repos at once
       └─ worktree   isolated checkout of a single repo, at <base-dir>/<branch>/<repo>
            └─ agent      coding-agent subprocess, --workdir on a worktree or on the workflow dir
```

- **You are an orchestrator, not an implementer.** Your job is to decide,
  delegate, observe and land; writing the code is the agents' job.
- **You do not commit either.** Committing is an agent's job too: a flow's
  commit task, or the agent's own prompt. You review, push and open MRs.
- **Isolation is per project, not per repo.** `workflows create` makes a
  worktree for *every* repo in the project on the same branch — even repos you
  think you won't touch. Cross-repo changes are the norm here, and a workflow
  whose repos are half-isolated cannot be pushed or MR'd as one unit.
- Layout: `<base-dir>/<branch>/<repo>`, base-dir defaults to
  `~/.worktrees/<project-slug>` — the slug is the lowercased project name with
  non-alphanumerics collapsed to `-` ("PBD Development" → `pbd-development`),
  so worktree paths never contain spaces. A legacy directory named after the
  raw project name is reused if it already exists. Slashes in the branch name
  become dashes in the directory name. `<repo>` is the repo's path relative to
  the project root, so a repo nested inside another (root repo `pbd-development`
  containing `api`) lands at `<branch>/pbd-development/api`; the workflow
  creates parents before the repos nested in them and removes deepest first.
- Project handles are `proj-<key>` (the bare key also works); agent IDs, task IDs
  and queue IDs are opaque strings.
- One agent per directory. The **queue scheduler enforces this**: a task whose
  `workdir` already has a live agent is not dispatched until that agent is gone,
  even when its dependencies are satisfied. Tasks with `use_worktree` are exempt —
  the engine gives each of them its own worktree, so they cannot collide.
  `agents spawn` is not policed: there, never point two agents at the same workdir.
- An agent spawned through `singl` runs **directly in `--workdir`** — it gets no
  implicit isolation. Create the workflow first, or the agent edits your live tree.

## Output contract

- Default output is markdown: rendered on a TTY, raw when piped.
- `--json` works on every non-streaming command. **Always use it when parsing.**
  All JSON uses snake_case field names (`work_dir`, `total_staged_adds`, ...).
- Exit codes: `0` ok, `1` error (message on stderr), `2` usage error. Check the code.
- Every noun answers `--help`, `-h`, `help`, or a bare invocation
  (`singl agents`) with its verb + flag reference; every verb answers `--help`
  with its flag defaults (`singl agents wait --help`). Explicit help exits 0.
- Global flags: `--server <url>`, `--json`, `--repo <path>`.
  Env: `SINGL_SERVER`, `SINGL_REPO`, `SINGL_FORMAT=json`. File: `.singl.json` in cwd or a parent.
- `--repo` defaults to the git root of the cwd, so most repo commands work bare.

## Bootstrap

```
singl status                       # daemon version + endpoint; spawns a local daemon if none runs
singl project list                 # configured project keys
singl project status --project proj-<key>
```

Every configured project is addressable immediately: `--project proj-<key>` (or
just `--project <key>`) loads it on first use, daemon-side. There is no load
step — `project load --name <key>` merely warms the cache and returns the lean
info in one call. Commands taking a project handle: all `project *`,
`diff all-repos`, `sync all`, `stash list-all|all|apply-all`, all `beads *`,
and `flow start --bead` / `queue add --bead`.

## Delegating work

**1 — isolate.** One command, worktrees for every repo in the project:

```
singl --json workflows create --project proj-<key> --branch feature/x
# optional: --base-dir ~/worktrees   (default ~/.worktrees/<project>)
# → {"branch_name":"feature/x","base_dir":"...","repos":{
#      "api":{"worktree_path":"~/.worktrees/<project>/feature-x/api","worktree_created":true,
#             "base_ref":"origin/main","base_commit":"<sha>"}, ...}}
```

Branches are cut from `origin/<default-branch>` per repo, after first running
`git fetch origin <default-branch>` (that ref only, 30s timeout, repos in parallel).
Each repo reports `base_ref` and `base_commit` — the ref and commit the branch was
cut from — so you can verify the base. If the fetch fails (offline, auth) the create
does not abort: it falls back to the local ref and sets a `warning` on that repo
(also in the daemon log); treat a warning as a possibly stale base. The workflow is
persisted (so `workflows list` and the TUI see it), and re-running the
same create is refused (`CONFLICT`) because the branch now exists. A create
also refuses when the branch already exists in any repo, locally or on origin
(this includes the default branch, e.g. `main`): nothing is created or
persisted, and the error names the repos. Pick a new branch name — a workflow
owns its branch and deletes it on removal, so it never adopts an existing one.
Exit code is `1` if any repo failed; check each repo's `error` field, the other
worktrees are real and already tracked.

**Deciding isolation is your job, before you spawn anything:**

- **Unrelated changes ⇒ separate workflows.** Each gets its own branch and its own
  worktree per repo, so it can be reviewed, landed and reverted independently.
- **One change ⇒ one workflow.** Then either a single agent, or several agents on
  *different* repo worktrees of that same workflow. Never two agents in one directory.
- **Never spawn an agent in the user's live checkout for feature work.** A bare
  `agents spawn --workdir <repo>` edits the tree the user is sitting in; that is only
  for read-only inspection or an explicitly throwaway quick fix.

Four unrelated changes = four `workflows create` calls on four branches, one agent
per worktree — not one agent fed four messages:

```
singl --json workflows create --project proj-x --branch feat/agents-wait
singl --json workflows create --project proj-x --branch feat/wait-all
singl --json workflows create --project proj-x --branch feat/smart-route-default
singl --json workflows create --project proj-x --branch fix/prompt-logging
# then one agents spawn per worktree, one task each
```

**2 — queue the work as a DAG.** Submit every task in one call and let the
daemon sequence them; you do not stay alive to babysit the chain.

```
cat > /tmp/tasks.json <<'JSON'
{"queue": "feature-x",
 "tasks": [
   {"name": "api", "title": "api: implement X",
    "workdir": "/home/me/.worktrees/<project>/feature-x/api",
    "prompt": "Implement X in this worktree. Run the tests. Commit your work on the current branch (descriptive message, no push, never --no-verify). Report what you changed and the commit hash.",
    "opts": {"effort": "medium", "timeout_secs": 1800}},
   {"name": "web", "title": "web: call the new endpoint",
    "workdir": "/home/me/.worktrees/<project>/feature-x/web",
    "prompt": "Call the new endpoint. Run the tests. Commit your work on the current branch (descriptive message, no push, never --no-verify). Report what you changed and the commit hash.",
    "opts": {"effort": "medium", "timeout_secs": 1800}},
   {"name": "review", "title": "cross-repo review", "after": ["api", "web"],
    "workdir": "/home/me/.worktrees/<project>/feature-x",
    "prompt": "Review both repos' new commits against the task. Report problems; do not fix them.",
    "on_failure": "continue"}
 ]}
JSON
singl --json queue add --file /tmp/tasks.json
# → {"queue_id":"feature-x","tasks":[{"id":"t1","state":"ready",...},...]}
```

**Nothing commits a queued task's or a spawned agent's work for you** — only a
flow has a commit step. So the prompt of every `queue add` task and every bare
`agents spawn` that changes files must tell the agent to commit its own work on
the current branch: a descriptive message, no push, never `--no-verify`, and
report the hash. Never write "do not commit" into such a prompt and then commit
for the agent.

`after` entries name other tasks in the same file (batch-local `name` keys,
resolved to task IDs daemon-side) or already-assigned task IDs. The batch is
accepted or rejected **as one unit** — an unknown name, a cycle or a missing
prompt/workdir refuses the whole submission, never half of it. A top-level
`"queue"` applies to every task that does not set its own; with no queue named
anywhere the daemon mints one and returns its ID.

Per-task keys: `name`, `title`, `workdir` (`work_dir` accepted too), `prompt`,
`after`, `priority` (higher dispatches first among ready tasks), `max_retries`,
`on_failure` (`block` — the default, dependents are skipped — `continue`, or
`abort-queue`), `bead_id` and `project` (step 2c; with `bead_id` the `prompt`
is optional), and `opts`: `model`, `effort`, `timeout_secs`, `backend`,
`use_worktree`, `max_turns`, `context_files`, `allowed_tools`. Unknown keys are
an error, so a typo is reported instead of silently submitting an empty prompt.

One task at a time takes the same options as flags:

```
singl --json queue add --workdir <dir> --prompt "..." --title "..." \
  --after t1,t2 --queue feature-x --effort medium --timeout 1800 --use-worktree \
  --context-file ./NOTES.md --allowed-tools Read,Edit,Bash --max-retries 1 \
  --on-failure continue --priority 1
```

Two things the queue now guarantees, which you used to have to remember:

- **Capacity is backpressure, not an error.** A queued task waits for a free
  agent slot instead of failing with an agent-limit error, so you can submit a
  20-task DAG against a pool of 4 and stop checking `agents stats` first.
- **One agent per working directory is enforced.** Two tasks pointed at the same
  `workdir` are serialised even if nothing links them in the DAG. Tasks with
  `"use_worktree": true` are exempt: the engine gives each its own worktree.

  **Nobody reclaims that worktree automatically** — not when the agent is
  removed (`agents remove`), not on daemon shutdown, not when the task
  reaches `done`. Its checkout under `~/.worktrees/<repo>/agent-<id>` and its
  `agent/<id>/<branch>` branch sit in the source repo until an operator
  clears them: the TUI's Worktrees view ('w'), or `git worktree remove` /
  `git worktree prune` by hand. A large `use_worktree` DAG accumulates one
  checkout and one branch per task — plan to sweep them afterwards.

**2b — when acceptance is uncertain, use a flow.** The rule that chooses
between the two: **a DAG is for work whose *shape* is known; a flow is for work
whose *acceptance* is not.** If you can write down the steps and their edges up
front, `queue add --file` is right. If the number of steps depends on whether a
reviewer is satisfied — "make this correct", "harden this until it holds" — you
cannot express that as a DAG, because the round count does not exist when you
submit. A flow is the daemon-side loop for it: implement → review → fix →
review, one round at a time, until a reviewer accepts or the cap is hit.

Each round is two fresh agents in the *same* work dir: a work task (`implement`
in round 1, `fix` afterwards) and a `review` task that depends on it. The
reviewer writes a structured JSON verdict the daemon parses; the task's exit
state is liveness only, never the accept/reject decision. An unparseable or
missing verdict is a reject plus exactly one re-review, then `errored` — never
an accept.

```
singl --json flow start --workdir ~/.worktrees/<project>/feature-x/api \
  --title "retry-after handling" \
  --prompt "Implement retry-after handling in this worktree. Run the tests." \
  --review-prompt "Focus on error paths and the tests." \
  --max-rounds 3 --effort medium --timeout 1800
# → the flow record: {"id":"f3","queue_id":"flow-f3","state":"pending","max_rounds":3,...}

singl --json flow wait --id f3 --timeout 3600 --interval 5
```

`flow wait` exit codes — the whole point of the verb, same contract as
`queue wait`:

| Exit | Meaning |
|---|---|
| `0` | `accepted` — a reviewer accepted the work in the flow's work dir |
| `1` | `rejected` — the round cap was reached with the reviewer still rejecting |
| `1` | `errored` or `cancelled` |
| `1` | `--timeout` expired with the flow still live (JSON carries `"timed_out": true`, plus `rounds` and `max_rounds`) |

`rejected` is a designed outcome, not a malfunction — but it still exits `1`,
because the work must not be landed on the strength of it. Read the findings
(`flow show`) and decide by hand.

**An accepted flow commits its own work.** Implement and fix steps are told not
to commit, so every reviewer reads an uncommitted diff. The moment a round's
verdict is accept, the daemon fires one more task into the flow's queue
(`flow-<id>`), in the flow's work dir, titled `<flow-id> r<N> commit`: an agent
that stages the change, commits it with a descriptive message, and neither
pushes nor switches branches. The flow is marked `accepted` in the same
transition that submits it, so **`flow wait` exiting `0` does not mean the
commit has landed** — the commit agent is usually still running. The task is
fire-and-forget: it is not a step of the flow (`flow show` and `flow tree`
do not list it; only its ID is on the flow record, as `commit_task_id` in
`--json`), and if it fails the flow stays `accepted`.

**A work step that commits anyway is recorded, not undone.** The implement and
fix prompts say plainly not to run `git commit` whatever the goal text says (a
goal that mentions a commit type or message describes the flow's own commit),
but an agent can still do it. The daemon records HEAD of the work dir when the
flow starts (`base_head` on the flow in `--json flow show`) and, per round, the
HEAD its work step started from (`base_head`) and, when the round settles,
`committed_head` if HEAD has moved; `flow show` prints a `Work step committed`
line for it. Reviewers are told the flow's base commit, so they review
`git diff <base>` — the committed and the uncommitted change together — and the
daemon never resets or rewrites the agent's commit. A retried round keeps its
base. The commit task treats "already committed, tree clean" as a normal
outcome: it commits only what is left and reports the existing commits.
A work dir that is not inside a git repo (one that merely contains nested
checkouts) has no HEAD to record and is not tracked.

Wait for it before you touch the branch:

```
singl --json queue list --queue flow-f3        # the "f3 r<N> commit" task and its state
singl --json queue wait --queue flow-f3 --timeout 900
# or: the commit agent shows up in `singl --json agents list` with the flow's work_dir;
# or: poll until `git -C <workdir> status --porcelain` is empty and HEAD has moved
```

(`queue wait` on a flow's queue can exit `1` for an earlier round's failed
step; read the commit task's own state from `queue list`.)

**You never run `git commit` or `singl commit create` in a flow's work dir.** A
hand commit races the commit agent, which then finds a clean tree. Once the
commit task is `done`, review the *committed* diff (`git -C <workdir> show`,
`singl --json diff branch --repo <workdir> --base main --head feature/x`), then
push and open the MR. If that diff is wrong, start a fix — a flow or an agent —
never amend by hand. The one fallback: the commit task `failed` (retry it with
`queue retry --id <task-id>`) or never ran at all (the daemon died between
accept and submit — no commit task in `queue list`). Then spawn a small agent
whose only job is to commit that work dir; say so explicitly in its prompt. The
commit is still an agent's, not yours.

**When the cap is the problem, continue the flow — do not start another one.**
A `rejected` flow means one thing only: the reviewer was still rejecting when
the round cap ran out. Nothing was wrong with the goal, and the rounds that ran
are the most valuable thing you have — every verdict, every finding, and the
tree the fixer has been working in. `flow continue` is how an orchestrator
authorises more rounds against that same record:

```
singl --json flow continue --id f3 [--rounds N]
# → {"flow":{...},"flow_id":"f3","max_rounds":6,"next_round":4}
```

Round numbering carries on where it stopped (a flow that ended at round 3 opens
round 4), the cap is *raised by* `--rounds` (default `3` more, exactly as
`--max-rounds` defaults to 3), and every round already recorded keeps its
verdict and findings — which is the point, because the next round's fix prompt
is composed from them. A new flow against the same work dir would throw all of
that away and hand its first reviewer a tree it has no account of.

Nothing else is re-specifiable: goal, `--review-prompt`, `--workdir` and both
option blocks stay the flow's own. If the *goal* was wrong, a continue is the
wrong verb — start a better-specified flow instead.

- **Continuable states: `rejected`, `errored`, `cancelled`.** An `accepted`
  flow is refused with CONFLICT (its work passed review; there is nothing to
  fix), and so is a `pending` or `running` one — that has not finished, so
  wait for it or `flow cancel` it first.
- **The 20-round ceiling still holds.** The raised cap must land inside the
  same 1..20 every flow is capped by, so a flow at 20 is refused whatever you
  ask for, and a smaller ask than you made is named for you ("ask for at most N
  more"). Both come back as BAD_REQUEST, as does a `--workdir` that has been
  removed since the flow started — the commonest case being a workflow whose
  worktrees were torn down.
- A trailing round that never reached a verdict (the usual shape of a
  `cancelled` flow's last one) is settled `errored` with a synthetic reject
  before round N+1 opens, and never reopened — so the next fixer is told the
  tree may hold a half-finished round. Check what is actually in there before
  building on it. A round that *did* reach a verdict is left as it is: that
  rejection is what the next round is for.

Flow states: `pending` → `running`, then one of `accepted`, `rejected`,
`errored`, `cancelled` — and `flow continue` is the one edge back out, from
any of the three non-accepted terminals to `running`. Verbs:

```
singl --json flow list  [--state running,accepted]
singl --json flow show  --id f3    # rounds, verdicts, findings, task and agent IDs
singl flow tree  --id f3           # ascii tree of flow → rounds → steps (--json for the node list)
singl --json flow continue --id f3 [--rounds N]   # more rounds, same goal, same tree
singl flow cancel --id f3          # marks the flow cancelled, stops the tasks it created
singl flow remove --id f3          # refused with CONFLICT while the flow is non-terminal
```

`flow start` flags: `--workdir` and `--prompt` are required; then
`--review-prompt`, `--max-rounds N` (1..20, default 3), `--title`, `--model`,
`--effort low|medium|high`, `--timeout <secs>`, `--backend claude|pi|herdr`,
`--context-file <p>` (repeatable), `--allowed-tools a,b`, `--reviewer-model`,
`--reviewer-effort`, `--smart-route[=bool]`, `--no-smart-route`. The reviewer
inherits the work options and `--reviewer-*` overrides only what it names.
Routing works exactly as it does for `queue add` and `agents spawn`, resolved
per block — so `--reviewer-model opus` still lets the classifier pick the
reviewer's effort.

Two flags that are deliberately *not* there:

- **`--use-worktree` does not exist, and `use_worktree` in the opts is
  refused** (BAD_REQUEST), not silently cleared. An isolated agent gets its
  own private checkout, so the reviewer would review a different tree than the
  implementer wrote, and each isolated agent merges back on its own, so a
  rejected round's work would already be merged. Isolation is *your* job,
  before the flow starts — create the workflow and point the flow at its
  worktree.
- **`--max-retries` is registered but rejected** with exit `2`: no per-task
  retry count reaches the daemon. A flow's liveness bound is `--timeout` and
  its round bound is `--max-rounds`.

**2c — issue-driven work with beads.** [beads](https://github.com/steveyegge/beads)
(`bd`) is an issue tracker for coding agents, kept in a repo's `.beads/`. It
is used automatically wherever it is there — nothing turns it on. Every
project is in one state: `ready` (bd installed and a `.beads` database
found), `not_initialized` or `not_installed`. The Live state section below
lists it for every project, with the handle to pass; `project status|info`
and `beads status` report it too. A project's beads are the `.beads` of its
root directory if there is one, else the `.beads` of each of its repos (every
issue then names its `repo`). A worktree always means its main repository.

**Always address beads by project:** pass `--project <handle>` (or `--repo
<abs path>`) to every `singl beads` verb and to `flow start --bead` / `queue
add --bead`; never rely on cwd, never `cd` somewhere to run a beads command,
and never run raw `bd` yourself — raw `bd` is for spawned agents inside their
own worktree, where it resolves to their project automatically. The reason:
one orchestrator drives many projects at once, and its cwd says nothing about
which project it means.

```
singl --json beads ready --project proj-x            # what can be started now
singl --json beads show  --project proj-x --id x-a1b
singl --json flow start --project proj-x --workdir <worktree> --bead x-a1b \
  --prompt "extra instructions, optional" --max-rounds 3 --timeout 1800
singl --json beads create --project proj-x --title "..." --type bug --deps discovered-from:x-a1b
```

With `--bead` the daemon builds the title and goal from the issue
(description, acceptance criteria, design, notes, dependency ids), appending
`--prompt` as extra instructions. It looks the bead up in the project that
owns `--workdir` (a worktree maps to its project), not in your cwd; a
`--project` that does not own `--workdir` exits `2` and names both (so does a
`--file` task's `project`, and nothing of the batch is queued). `--bead`
and `--jira` together exit `2`, as do `queue add --bead` and `--use-worktree`
(a merge-back that fails still ends a task `done`, so the bead would close
with the work unmerged). The lifecycle runs daemon-side, so it happens
whether or not you are waiting:

| When | The bead |
|---|---|
| `flow start --bead` / `queue add --bead` | `in_progress`, assigned to the actor `singularity` (refused if another actor holds it, if it is closed, or if an open `blocks` / `conditional-blocks` dependency blocks it — so queue a blocked bead only after its blocker has closed) |
| flow `accepted` **and** its commit task `done` | closed; the reason carries the commit hash |
| flow `rejected` / `errored` / `cancelled`, or accepted with a commit step that did not succeed | stays `in_progress`; a comment names the flow and how it ended |
| `queue add --bead` task `done` | closed with the commit hash (the daemon adds "commit your work" to the prompt itself) |
| that task `failed` / `cancelled` / `skipped` | stays `in_progress`; a comment |
| should close, but the work made **no new commit** | stays `in_progress`; a comment says so |
| should close, but bd refuses (a blocker or open child added during the work, another actor took it) | stays `in_progress`; a comment gives bd's reason, the commit and the `beads close --force` command. Not retried by itself |

A `flow continue` or `queue retry` is reported again when it ends again, so a
later success closes the bead (a flow of a feature run closes nothing, and
limits `queue retry`: step 2d). `flow show|list` and `queue show|list` carry
the bead id (`bead_id` in JSON). Agents that flows and queued tasks spawn in a
`ready` repo are told so at the end of their prompt (the project, the beads
directory, `bd prime`, and to file follow-ups with `bd create` instead of
TODO comments) and get `BEADS_DIR` set, so their raw `bd` reaches the right
database: for work on a bead, that bead's workspace; otherwise the only one,
or the one of the repository the work directory is in. In a workflow
directory that spans several per-repo workspaces, work without a bead gets no
`BEADS_DIR`: the paragraph names them all, and `bd` picks by the worktree it
runs in.

Verbs:

```
singl --json beads status  --project proj-x                  # state, bd/bv versions, workspaces, counts
singl --json beads list    --project proj-x [--status open] [--priority 1] [--label a,b] [--assignee u] [--limit 0]
singl --json beads ready   --project proj-x
singl --json beads show    --project proj-x --id x-a1b       # with dependencies and comments
singl --json beads graph   --project proj-x --id x-e1        # a bead and everything it needs, in layers [--all-states] [--depth N]
singl --json beads create  --project proj-x --title T [--description D] [--type bug] [--priority 1] [--labels a,b] [--deps id,type:id]
singl --json beads update  --project proj-x --id x-a1b [--status S] [--priority P] [--assignee A] [--title T] [--description D]
singl --json beads close   --project proj-x --id x-a1b --reason R [--force]
singl --json beads comment --project proj-x --id x-a1b --body B
singl --json beads dep add    --project proj-x --id x-a1b --on x-c2d [--type blocks]
singl --json beads dep remove --project proj-x --id x-a1b --on x-c2d
```

**Read the graph before you split a feature.** `beads graph` is read-only. Its
scope is the target plus every bead the target needs, directly or
transitively: `blocks` / `conditional-blocks` / `waits-for` dependencies, and
the children of a parent (a child target does not pull in its parent). Layer 0
waits for nothing unfinished, layer N for something in layer N−1. Each bead has
a `state`: `ready`, `waiting`, `needs_decision` (an open `decision` bead: ask
the owner, never decide or implement it), `blocked_by_run` (`held_by.run` holds
it, or with `held_by.bead` a bead it needs), `held` (`in_progress` for
`held_by.actor`; `singularity` there means a flow or task is on it, or one
ended without closing it) or `closed` (hidden without `--all-states`; `counts`
covers the whole scope). Read `overlaps` and `warnings` too: a `ready` bead
with `parent_blocked`, `status_not_open`, `waits_for_gate`, `deferred_until`,
`gate_open` or `not_work` is not work to start as it is (`bd ready` does not
offer it, or it is a gate or another bd record such as a `message` or
`molecule`, and no work). A `depth_limit` warning means `--depth` hid beads. A
dependency cycle exits `1` and names the cycle. `run` names the live feature
run that has this target, or is `null`; the states stay those of bd.

On `waits-for` the graph is stricter than bd. For the graph, X that
`waits-for` Y needs Y itself closed (and with it Y's children). bd waits only
for Y's children: all of them, or one with the `any-children` gate, and not at
all when Y has none. So `bd ready` may offer a bead that the graph calls
`waiting`, and a cycle through `waits-for` that the graph refuses need not be a
deadlock in bd. Keep the graph's order; if the cycle is wrong, report it to the
owner or fix the edge. `feature flow` starts a bead only when both readings
allow it.

For a whole feature, use a feature run (step 2d). Without one, you can use
the graph with plain `flow start --bead`: take the lowest
layer's `ready` beads, run one flow per bead on your workflow's worktree, one
at a time, and run `beads graph` again after each. A bead closes only after its
flow's commit step, which `flow wait` does not wait for, so wait for the commit
task and see the bead `closed` before you start a dependent. Check that
yourself: `flow start --bead` refuses a bead only while it is closed, while its
own `blocks` / `conditional-blocks` dependency is open, or when another actor
holds it. It does not look at `waits-for`, children, parents or `defer_until`.
The bead of a bare epic has no work of its own: close it yourself once all it
needs is closed.

Every answer says what it resolved: JSON carries `project` (handle, empty for
a repo outside any project), `beads_dir` (absolute) and `resolved_from`
(`flag` | `env` | `config` | `cwd`); markdown starts with a header line naming
project and prefix. Without `--project`/`--repo` the cwd's git root is used,
which exists for humans: when stdout is not a terminal, one warning line on
stderr names the project it resolved to (the exit code does not change). The
one exception is `beads install`, which is about the host `singl` runs on and
has no cwd fallback: without `--project`/`--repo` the three fields are there
and empty, and the header says `this host`. When
several repos of a project have their own beads, an issue id picks its
workspace by prefix, and `beads create` needs `--repo-name <repo>` (or
`--repo <path>`).

A command that needs beads and finds them not `ready` exits `1` with the
reason and the exact next command; a failing `bd` exits `1` with bd's own
stderr. **singularity never installs or initialises anything unasked.**
`beads install [--viewer]` and `beads init --project proj-x [--prefix p]`
print a plan and do nothing; `--run` executes it. Do not add `--run` without
the user's consent. `init` runs `bd init --non-interactive` in the main
repository root, and bd also writes `AGENTS.md`, `CLAUDE.md`, agent config
directories and git hooks. `install` runs on the host `singl` runs on, and a
command that may prompt is refused without a terminal.

**2d — a feature, as one run.** To build a feature from beads, take one
target bead (usually an epic). Its feature run holds everything below it, on
one branch, and lands once.

1. **Read the graph first.** `singl --json beads graph --project P --id T`.
   Check `overlaps` (beads another run holds), `needs_decision` and
   `warnings`. Overlaps: work around them, or ask the owner to make the shared
   bead its own small feature and land it first. Open decisions: ask the owner
   **now**, before you start. Do not decide for them.
2. **Start the run.** `singl --json feature start --project P --target T`.
3. **Split the graph into flows.** You decide this, not the daemon.
   - Group small beads that touch the same files or the same concept, and
     whose acceptance criteria one reviewer can check in one pass (about 2-4
     beads, under ~400 changed lines together).
   - Give a bead its **own flow** when it is big, risky, or hard to review:
     database migrations, dependency or lockfile upgrades, security or
     permission logic, public API changes, wide refactors.
   - Never group beads from different layers unless the later bead needs only
     the earlier bead, and both are small.
   - Never group a migration with the code that uses it.
4. **Order.** Lower layers first. Within a layer, the riskiest first (fail
   early), then the ones that unblock the most beads.
5. **Run one flow at a time.** `singl --json feature flow --run R --beads a,b`
   then `singl --json feature wait --run R --timeout 7200` (not `flow wait`).
   Exit `0`: read `feature status`, choose the next flow. A bead back at
   `ready` (`not_attempted`) goes into the next flow. On `waiting_human`,
   answer only from the beads, the house rules and the closed decisions;
   anything else goes to the owner. Then wait again.
6. **A rejected or errored flow:** read `flow show`. Then use `flow continue
   --id F [--rounds N]` when the findings converge. Never start a new flow for
   the same beads, never fix by hand, never commit. If the goal itself was
   wrong (a bead's text is wrong), fix the bead text with `beads update`, then
   `flow cancel`, then a new `feature flow`. When only the commit step failed,
   retry it (`queue retry`; the reason names the task) **before any other flow
   of the run starts or goes on**: after that the retry is refused. If the
   retry does not help, give those beads the **next** flow, so that its commit
   step commits their work and marks them. If another flow commits that work
   first, a later flow for those beads makes no new commit and they stay
   `failed`: report that to the owner. A failed flow leaves its changes
   uncommitted in the tree, and the commit step of the **next** flow commits
   whatever is there. So continue a failed flow before you start another one
   when you can; `feature flow` answers a warning when the tree is dirty, and
   one when it makes a retry impossible. Its agents are told not to remove
   another bead's uncommitted work without asking; answer such a question only
   from the beads and the run's records, else ask the owner.
7. **Review findings.** For each finding of an accepted flow (minor ones
   included), decide:
   - It must be fixed before the feature ships → `beads create … --deps
     discovered-from:<bead>` and `beads dep add --id <target> --on <new>`.
     The new bead joins the graph at the next sweep. While it blocks an epic
     target, bd holds every child of that epic, so `feature flow` refuses
     them: put the new bead in the next flow (it may share that flow with a
     child).
   - Otherwise → `beads create … --deps discovered-from:<bead>`, outside the
     graph.
8. **Land** when `feature status` says `ready_to_land`. First run
   `feature land --run R --dry-run`, then `feature land --run R` (or, when
   the project sets `land.auto` or the run was started with `--auto-land`,
   the daemon lands it by itself within 30 s; read `feature status` for the
   outcome). On `conflict` or `hook_failed` (a pre-land hook found a
   problem, such as a migration number that is not above the highest on
   the default branch): run `feature flow --run R --update` (its goal quotes
   the last real land's conflicts or hooks' output; a dry run records
   nothing, so after a dry run the agent finds the conflicts by its merge),
   `feature wait`, then land again. A
   hook only detects; never fix its finding by hand (a hook that changed
   files lists them in `changed`: the update flow decides what to keep). A
   hook that committed lists that in `moved`, and the land refuses while
   the branch has those commits: report them to the owner, and start **no
   update flow (and no other flow) before the owner has taken them off**
   (`feature land --run R --dry-run` names them and the `git reset --keep`
   to use); a flow commits on top of them, and the reset would then take
   its work off too. Then the update flow and the land as above. On `merge_failed`:
   nothing was merged; read `reason` (for example git refused to overwrite
   an untracked or ignored file in the checkout of the default branch); that
   is the owner's checkout, so report it to the owner, then land again when
   it is fixed. On `push_failed`: everything is merged locally, the push to
   origin was refused (origin has commits the merge lacks, or there is no
   origin); nothing is forced; report it to the owner, and land again after
   the fix, which pushes and closes. On `check_failed`: run an update flow (its goal has the check's
   output), or, when the failure is a bead's own fault, file a bead for it
   (as in step 7, a blocker of the target) and give it a flow; then land
   again. A done bead takes no new flow. On `branch_moved`: someone
   committed on the run's branch during the land; look at that commit
   (`git log`) before you land again, which checks and merges it. On
   `default_moved`, `partial`,
   `close_failed` or `interrupted`: land again (a land goes on from what is
   merged). After `partial`, the run takes no bead flow and no abandon; when
   the next land stops with `conflict` or `check_failed` in a repo that is
   not merged, the update flow fixes it as above (its goal tells the agent to
   leave the merged repos alone). A land refuses a commit made in a merged
   repo after its merge: report that to the owner. When everything is
   merged and only the close and cleanup are left, a land (and its dry run)
   also refuses a dirty worktree, as the cleanup removes it: report that to
   the owner (`--keep-workflow` closes the beads and keeps the workflow). On `refused`: read `reason` (a live flow, a dirty worktree, a
   bead not done, the main checkout with uncommitted changes) and fix that
   first, or ask the owner when it is their checkout.
9. **Stopped** (a bead failed and nothing else can run): report to the owner
   the failed bead, its flow, the last findings and the branch. Do not abandon
   on your own.

Never: run two flows in one run at the same time; `flow start` or `queue add`
in a run's worktree; work on a bead outside the graph in a run; implement a
`needs_decision` bead or guess a decision; close, reopen or reassign a run's
beads with `beads close/update`; resolve merge conflicts yourself; push or
deploy (a land pushes commits only when the project sets `land.push`; its
cleanup deletes the run's branch on `origin` if it is there);
`feature abandon` without the owner's approval.

```
singl --json feature start   --project proj-x --target x-e1 [--branch B] [--base-dir D] [--rules-file F] [--no-overlap] \
  [--auto-land]
# → {"project":..,"beads_dir":..,"resolved_from":"flag","run":{"id":"fr1","state":"active","branch":..,
#     "workflow_dir":..,"slot":0,"runtime":{"env":{"API_PORT":"18100"},"setup_run":{"exit":0,..}},
#     "base":{"api":{"ref":"main","commit":..}}},
#    "claimed":[..],"not_claimed":[{"bead":"x-d1","why":"decision"}],"warnings":[]}
singl --json feature flow    --run fr1 --beads x-e1.1,x-e1.2 [--prompt "extra"] [--workdir <dir in the workflow>] \
  [--review-prompt T] [--max-rounds 3] [--effort E] [--timeout 1800]      # and every other `flow start` flag
# → the flow record, as for `flow start`, with "run_id", "bead_ids", "project" and "warnings"
singl --json feature wait    --run fr1 [--timeout SECS] [--interval 5]
# → {"outcome":"idle","run":{..,"state":"active"},"flow":{..},"waiting":[],"next":{"ready":[..],..},"timed_out":false}
singl --json feature flow    --run fr1 --update [--prompt "extra"]      # an update flow: no beads
singl --json feature status  --run fr1
singl --json feature list    [--project proj-x] [--state active,ready_to_land]
singl --json feature land    --run fr1 [--dry-run] [--keep-workflow] [--no-check] [--no-wait]
# → {"project":..,"beads_dir":..,"resolved_from":"flag","run":"fr1","state":"landed","dry_run":false,
#    "outcome":"landed","merge_style":"merge",
#    "repos":{"api":{"base_ref":"main","update":"merged","update_commit":..,"default_at_update":..,
#             "hooks":[{"name":"migration-order","kind":"ordered_prefix","exit":0}],
#             "merge":{"style":"merge","commit":..,"default_before":..,"feature":..,"merged":true},
#             "pushed":false},
#             "web":{"base_ref":"main","update":"no_commits"}},
#    "check":{"command":"make check","exit":0,"duration_secs":212},
#    "close_order":["x-e1.1","x-e1.2","x-e1"],"closed":[..],"workflow_removed":true,"warnings":[]}
singl --json feature abandon --run fr1 [--remove-workflow]
```

- `start` creates the workflow itself (do not run `workflows create` first). It
  cuts the branch from the **local** default branch of every repo, not from
  origin (a warning says when local is behind); the default name is
  `feat/<target>-<title>` (or the project's `feature_runs.branch_template`,
  with `{target}` and `{slug}`). It claims every `open` bead of the scope that nobody
  holds: `in_progress`, assignee `singularity`, metadata `singl.run`,
  `singl.branch`, `singl.state=queued`. `not_claimed` gives the reason for the
  rest (a decision, held by a run or actor, a status that is not `open`, a bd
  record that is no work). Closed beads are in neither list. `CONFLICT`: the
  target is closed, held, not claimable or has a run already; the branch
  exists; a dependency cycle; with `--no-overlap`, a bead of the graph that
  another run holds; no free runtime slot (the error names the runs that
  hold them). With the project's `runtime` block the run takes the lowest
  free slot (`run.slot`) and its env (`run.runtime.env`), and
  `runtime.setup` runs once in the workflow dir; a setup that fails fails
  the start (its output is in the error), and the teardown runs. `start`
  waits for the setup however long it takes (up to `check_timeout_secs`);
  an interrupt stops only the wait, and the daemon finishes the start, so
  look with `feature list` before you start again. While the setup runs,
  `flow`, `land` and `abandon` of the run are refused. A stop of the daemon
  kills every setup, teardown, hook and check that runs (none runs on
  without a daemon; after a SIGKILL of the daemon they can). A setup that a
  stop cut off is not run again: the run then refuses `flow` and `land`
  with that reason; abandon it and start again. A teardown that a stop cut
  off runs again in the next daemon, its slot stays held until it has
  ended, and the workflow (where it runs) is kept for it: a land stays
  `landing` at its cleanup, and the next daemon finishes it (the teardown,
  then `workflows remove`); `abandon --remove-workflow` keeps the workflow
  and says so (remove it once `feature status` shows the teardown ended);
  a failed start whose teardown was cut keeps the run, and the error says
  to end it with `feature abandon --run <id> --remove-workflow`. A failed
  start leaves nothing behind otherwise. If its undo fails
  too, the error names the run that is kept; `abandon` it.
- `flow` is one adversarial review flow for several beads. The daemon builds
  the goal: each bead (with the owner's answer on each closed decision it
  needs), what is on the branch already, the beads left for later, the house
  rules (the project's `feature_runs.house_rules`, then its
  `house_rules_file` as the main checkout has it, then the run's
  `--rules-file`; a later one wins) and your `--prompt`. Every bead must be `ready`
  or `failed`, or need only beads that are done or in `--beads`. **Ready here
  means ready by the graph's rule and by bd's:** a `waits-for` that only one
  of them accepts, a blocked or deferred parent, and the other hold warnings
  of `beads graph` refuse the bead, and the message says that the two readings
  disagree. `CONFLICT` also for: another flow of the run that is live (its
  commit step included) or whose end is not written yet; a bead that is
  `closed`, `needs_decision`, `blocked_by_run`, `held`, `in_flow`,
  `done_on_branch` or not held by the run; the epic target, which has no flow
  of its own; a run that is not `active`, `stopped` or `land_failed`; a
  dependency cycle. `--workdir` outside the workflow is `BAD_REQUEST`. There
  is no `--bead` or `--jira`.
- The reviewer of such a flow judges each bead (`verdict.beads` in `flow
  show`): `met`, `not_met` or `not_attempted`. An accept with a `not_met` or a
  missing bead, or with every bead `not_attempted`, is a **reject**, and the
  flow goes on as after any reject. After an accept and its commit step, each
  `met` bead is `done_on_branch`: it stays `in_progress` in bd with the label
  `singl:on-branch`, metadata `singl.state=done_on_branch` and `singl.commits`
  (`repo@hash`), and a comment. It counts as done for the rest of the run and
  closes only when the feature lands. A `not_attempted` bead is `ready` again.
  A flow that ends otherwise, whose commit step fails, or that made **no new
  commit** leaves its beads `failed`, each with a comment.
- `flow continue` (and `flow retry-step`) work on a run's flow while the run
  has no other flow at work and the flow's beads are still its own; the beads
  go from `failed` back to `in_flow`. A bead that a later flow took, or one
  that is done on the branch, refuses it. `flow remove` waits until the end is
  written. When another flow has worked since this one did, only commits made
  **after** the continue count as its own: if its work is on the branch
  already and the new rounds add nothing, the beads are `failed` (no new
  commit).
- `flow --update` is an update flow: no beads. Its agent merges each local
  default branch into the run's branch without committing, resolves the
  conflicts by the project's `feature_runs.merge_rules` (generated files:
  run the generator), and makes the land's check pass; the reviewer reviews
  that, and the commit step commits the merge. The goal quotes the last
  land's failure (conflicting files, the end of the check's output). It is
  allowed while the run is `active`, `waiting`, `stopped`, `ready_to_land` or
  `land_failed`, and like any flow it ends `idle` or `flow_failed` in
  `feature wait` (no new commit is `flow_failed`). `--update` and `--beads`
  do not go together.
- `land` lands the run into the **local** default branch of each repo, and
  pushes the merge only when the project sets `land.push` (its cleanup's
  `workflows remove` does delete the run's branch on `origin` when the branch
  is there; nothing else is pushed). One land per project runs at a time: another waits for it,
  or with `--no-wait` is `CONFLICT`. It refuses (`outcome: refused`, exit
  `1`) a run that is not `ready_to_land` or `land_failed`, a live or
  unsettled flow, a live agent in the workflow, uncommitted changes in a
  worktree of the run, a bead of the scope that is not done, an open
  decision, and a main checkout that has the default branch checked out
  with uncommitted changes to tracked files. Then: **update** (merge each
  default branch into the run's branch; a conflict in any repo changes
  nothing anywhere: `conflict`), **hooks** (`feature_runs.land.hooks`, in
  each repo that lands, in its worktree: `run` is a command, `builtin:
  "ordered_prefix"` with `dirs` refuses a new entry in such a directory whose
  number is not above every number there on the default branch, or that
  shares its number with another new one; every hook runs, a failure is
  `hook_failed` with each hook's output in `repos.<repo>.hooks`, nothing is
  merged; a hook must never change files: one that changes a worktree
  fails, also with exit 0, with the changed paths in `changed`, and the
  changes stay there uncommitted, so a new land refuses until an update
  flow commits them or they are removed; one that moves HEAD in a worktree
  (a commit, a reset, a checkout) fails too, with `moved` in its result, and
  a new land refuses while the run's branch has a commit that a hook made:
  nobody reviewed it; take it off as the reason says, and report it to the
  owner), **check** (`feature_runs.check`,
  once, in the workflow dir, with the run's env, bounded by
  `check_timeout_secs`, default 1800; a non-zero exit is `check_failed`
  with the last 100 lines, at most 16 KiB; the update merge stays on the branch), **merge** (`feature_runs.land.merge_style`: `merge`, a
  `--no-ff` merge commit, the default; `squash`; `ff`), **push** (only with
  `land.push`: the merge commit to `origin`, never forced; refused:
  `push_failed`, everything stays merged and a new land pushes and closes),
  **close** (the beads
  that are done, in dependency order, the target last: closed as
  `singularity` with the reason `landed in api main at <sha>, web main at
  <sha> (feature run fr1; bead commits api@...)`, `singl.state=landed`, the
  label removed) and
  **cleanup** (`runtime.teardown`, once, then `workflows remove`; not with
  `--keep-workflow`, which still runs the teardown). A repo with
  no commits on the branch is skipped (`update: no_commits`). The default
  branch moves only if it is still where the update saw it (else
  `default_moved`, nothing merged; `partial` when other repos are merged
  already), and the merge takes the branch at the commit the check ran on
  (a commit made on it during the land: `branch_moved`, nothing merged).
  Where the default branch is checked out, that checkout moves with it as a
  fast-forward: index and files, never over an untracked or ignored file
  (git refuses, `merge_failed`, nothing moved); where it is not, only the ref
  moves. The style is the one the project had when the run started.
  `--no-check` needs `feature_runs.land.allow_skip_check`. `--dry-run`
  fetches, computes each merge with `git merge-tree`, and says the outcome
  (`would_land` or `conflict`), the hooks and the check (`planned: true`), the
  style and the close order; it runs no hook or check and changes nothing
  else. Exit `0` only for `landed` and `would_land`. After
  `partial`, `close_failed` or `interrupted` (the daemon stopped in the
  middle; a stop after everything is merged is finished by the daemon
  itself), land again: what is merged stays merged, and the run takes no
  bead flow and no abandon while part of it is merged; an update flow
  (`feature flow --update`) fixes a conflict or failed check in the repos
  left, and changes nothing in the merged ones (a land refuses a commit on
  the branch of a merged repo after its merge). When everything is merged
  and only the close and cleanup are left, the land and its dry run also
  refuse a live agent, a worktree with another branch or a git operation, and
  (unless this call has `--keep-workflow`, which decides for the retry)
  uncommitted or untracked files in a worktree; the cleanup that a restarted
  daemon does on its own keeps the workflow in those cases and says why in
  `workflow_error`. Every repo is verified before
  the first default branch moves, so a move during the check merges nothing. A land that does not land
  leaves the run `land_failed`; `status` shows the last land in `run.land`.
- The project's `feature_runs` block in `projects.json` (the only place)
  sets `branch_template`, `check`, `check_timeout_secs`, `land.merge_style`,
  `land.allow_skip_check`, `land.hooks`, `land.push` (default off),
  `land.auto` (needs a `check`; a failed auto land is not tried again until
  the run is `ready_to_land` again), `house_rules`, `house_rules_file`,
  `merge_rules` and `runtime`: `slots` (how many runs may be active; a slot
  is free when its run has ended and its teardown has run), `env` (with
  `{slot}`, `{port}` = `port_base + slot*port_step`, `{run}`,
  `{branch_slug}`; `BEADS_DIR` and `SINGL_*` names are refused; it goes,
  with `SINGL_RUN`, `SINGL_BRANCH`,
  `SINGL_WORKFLOW_DIR` and `SINGL_SLOT`, to every agent of the run's flows,
  to setup, teardown, the hooks and the check), `setup`, `teardown` (each
  once per run, in the workflow dir; a teardown also runs after a failed
  setup, at a land and at an abandon), and `exclusive` (steps among `setup`,
  `hooks`, `check`, `teardown` that run one at a time in the project). A
  hook's env also has `SINGL_REPO`, `SINGL_DEFAULT_BRANCH`,
  `SINGL_BASE_COMMIT`, `SINGL_MERGE_BASE`, `SINGL_FEATURE_BRANCH`,
  `SINGL_FEATURE_COMMIT` and `SINGL_ADDED_FILES` (a file listing the paths
  the branch adds). `land.after_land` and `flow_defaults` are kept but not
  done by this version; a land warns. A wrong value is `BAD_REQUEST`.
- `queue retry` of a run flow's task is `CONFLICT`, with one exception: the
  commit step of an accepted flow, while no other flow of the run is live or
  unwritten and none has started or gone on since. For any other step use
  `flow retry-step` or `flow continue`. A retry of an older task whose work
  dir is in a live run's workflow is refused too, and so is one of a task of
  an ended run's flow.
- `wait` blocks until the run's current flow has ended **and** its end is
  written: the commit step has settled and the beads are marked. The current
  flow is the live one, else the one that started or went on last. Exit `0` only
  for `outcome` `idle` (no live flow; the last one was accepted, or there was
  none; `run.state` says what is next). Exit `1`: `flow_failed` (rejected,
  errored, cancelled, commit step failed, or no new commit; `reason` says
  which), `waiting_human` (returns early; `waiting` names each task and
  question) and `timeout` (`timed_out: true`; `reason` says when bd refuses the
  marks, which the daemon retries). The default timeout is none.
- `status` is the graph of the target with the run's states, plus `run`
  (`state`, `default_moved`: per repo, commits on the default branch that the
  run's branch lacks), `next` (`ready`, `needs_decision`, `blocked_by_run`,
  `failed`), `flows` (with `bead_ids`, `rounds`, the commit task and
  `settled`), `scope_log` and `progress`. A done bead has its `flow` and
  `commits`. In a run, `ready` means the run holds the bead; a bead it does
  not hold is `waiting`, with a `not_claimed` warning that says why. The scope
  is **live**: on every `status`, and every 30 s in the daemon, a bead that
  joins the graph is claimed (`added_by: "sweep"`, "Added since start") and one
  that leaves gets its prior status, assignee and `singl.*` metadata back, both
  logged in `scope_log`. So `status` can write to bd. A cycle sets
  `run.scope_error`; then `beads` is empty, nothing is claimed and no flow
  starts until the edge is fixed. Run states: `active`, `waiting` (for a
  decision, another run or a bead it cannot claim), `stopped`,
  `ready_to_land`, `landing`, `land_failed`, `landed`, `abandoned`.
- `abandon` cancels the live flow (or its commit step) and gives every bead the
  run still holds its prior status and assignee back. A bead with work (done,
  failed or in a flow) keeps `singl.run` and `singl.branch`, gets
  `singl.state=abandoned` and a comment that says where the work is. A bead
  somebody else took, or that is closed, is left alone (`left`). The branch and
  worktrees are kept and `remove_command` removes them; `--remove-workflow`
  does that at once, deleting the branch locally and on origin together with
  uncommitted work (it asks first on a terminal, and does not ask a script).
  Never abandon a run without the user's approval. If a bead cannot be
  released the command exits `1` and the run stays; run it again. It is
  refused while the run lands, when a land merged part of it, and while
  its start's setup still runs. It runs and waits for
  `runtime.teardown` once (before `--remove-workflow` removes the
  workflow); a failed teardown is a warning, and the slot is free all the
  same (not for one that a stop cut off: see `start`).
- While a run lives, `flow start` and `queue add` are refused (`CONFLICT`) with
  a `--workdir` inside its workflow, so is `flow continue` of an older flow
  there, and `--bead` is refused for a bead the run holds.
- `start` needs `--project` (or `--repo`); the other verbs take it only as a
  check. No feature verb uses the cwd. Exit `0` ok, `1` error (unknown run or
  bead: `NOT_FOUND`), `2` usage.

**3 — wait for the queue, then read the results.** `queue wait` blocks by
polling the daemon (no streaming) and fully supports `--json`:

```
singl --json queue wait   --queue feature-x --timeout 3600 --interval 5
singl --json queue wait   --id <task-id>   --timeout 3600 --interval 5   # one task
singl --json queue list   --queue feature-x [--state failed,skipped]
singl --json queue show   --id <task-id>            # includes agent_id
singl queue graph  --queue feature-x                # ascii dependency tree (--json for the DAG)
singl --json queue queues                           # every queue with its state tallies
```

Task states: `blocked` → `ready` → `running` → `done`, plus `failed`,
`cancelled` and `skipped` (a dependency failed under `on_failure: block`).
**Agents: do not end your turn while something is still running.** A turn end
is a completion, and a queued task's agent is terminated the moment its task is
terminal, so a test run or watch you left in the background (a `Monitor`, a
`run_in_background` command) dies unread. Run it in the foreground, or wait for
it, before you answer. The daemon enforces this for `claude` and `herdr`
agents: a turn that ends with background work the agent started and never
looked at again (no `TaskOutput`/`BashOutput`/`TaskStop` call) is not `done` —
the task ends `failed`, with the reason in the agent's `error`, and a flow step
that does this is a failed step, so the flow never reviews the unfinished work.
`queue retry` it, and tell the agent in the prompt to run long commands in the
foreground. Put that sentence in the prompts you write.

A running task turns `waiting_human` when its agent stops to ask a question
(see "Questions" below); it goes back to `running` once the questions are
answered.

`queue wait` exit codes — the whole point of the verb, so check them:

| Exit | Meaning |
|---|---|
| `0` | the queue drained and every task is `done` |
| `0` | a task is `waiting_human` — returned **early**, naming the task and its question; answer it, then wait again |
| `1` | the queue drained but at least one task `failed`, was `cancelled` or was `skipped` |
| `1` | `--timeout` expired (JSON carries `"timed_out": true` and the last tallies) |

Without `--queue` it waits for every queue on the daemon at once. Default poll
`--interval` is 5s; `--timeout 0` (the default) waits forever, so always pass a
timeout for unattended work.

`queue wait --id <task-id>` waits for that one task, whatever else its queue is
doing (not combinable with `--queue`). Like `flow wait`, it exits `0` **only**
when the task is `done`. It exits `1` when the task ends `failed`, `cancelled`
or `skipped`, when `--timeout` expires, and also, returning early, when the task
is `waiting_human`: answer it, then wait again. `--json` carries `task_id`,
`outcome` (`done | failed | waiting_human | timeout`), the `task`,
`waited_secs` and `timed_out`.

Each task carries the `agent_id` of its most recent attempt, so the transcript
stays reachable after the task finishes: `singl --json agents output --id
<agent_id> --offset <n>`. The agent's process, however, is not: the scheduler
terminates a queued task's agent the moment the task reaches a terminal state
(`done`, `failed`, `cancelled`) so its working directory is genuinely free for
the next task. `agents input`/`agents kill` on that agent_id after the fact
are no-ops or errors — a correction to a finished queued task is a new queued
task, not a follow-up message.

Steering a queue in flight:

```
singl queue retry  --id <task-id>                   # requeue a failed/cancelled/skipped task (feature runs limit it, step 2d)
singl queue cancel --id <task-id>                   # or --queue <id> for the whole queue
singl queue pause  --queue <id>                     # stop dispatching new tasks; running ones continue
singl queue resume --queue <id>
singl queue remove --queue <id>                     # forget a drained queue + delete its state file (a run flow's queue: refused until the flow's end is written)
```

`remove` is refused while any task is still `running`; cancel or wait first.

**4 — escape hatch: one agent, right now.** `agents spawn` is the single-shot
path — a read-only inspection, a throwaway fix, or work with no dependencies
worth declaring. It bypasses the queue entirely: no dependency ordering, no
backpressure (it fails with an agent-limit error once the pool is full) and no
one-agent-per-directory check.

```
singl --json agents spawn --workdir ~/.worktrees/<project>/feature-x/api \
  --prompt "Implement X in this worktree. Run the tests. Commit your work on the current branch (descriptive message, no push, never --no-verify). Report what you changed and the commit hash." \
  --effort medium --timeout 1800
# → {"agent_id": "a1b2c3"}
```

Flags: `--model`, `--effort low|medium|high`, `--max-turns`, `--timeout <secs>`,
`--backend claude|pi|herdr`, `--smart-route[=bool]`, `--no-smart-route`.

Smart routing is **on by default**: a Sonnet classifier reads the prompt and
picks the model (planning → opus, implementation → sonnet), the effort
(low/medium/high) and the one-line summary shown in `agents list` and the TUI.
Passing `--model` or `--effort` overrides only the corresponding part of
routing — the classifier still runs and still supplies the rest. It is skipped
only when you pin both, leaving it nothing to decide. Pass `--no-smart-route`
(or `--smart-route=false`) to disable routing and use backend defaults. If the
classifier fails or is skipped, the agent starts on backend defaults, an
`error` output entry says so where it failed, and the summary is generated by a
separate cheap one-shot call instead. `--max-turns` is claude-only — pi has no turn limit and says so
in the agent output; use `--timeout` there. Model short names
(`sonnet`/`opus`/`haiku`) are mapped per backend by
`~/.config/singularity/models.json`.

**One discrete task = one agent.** Never grow an agent's scope after spawning; a
new task means a new task in the queue (and, if unrelated, a new workflow).

Observe a spawned agent by polling, not streaming:

```
singl --json agents get    --id <id>                # state: idle routing starting running complete error killed
singl --json agents output --id <id> --offset <n>    # incremental; n = entries already consumed
singl --json agents list
singl --json agents stats                           # active/max — only matters for bare spawns
singl --json agents wait     --id <id> [--id <id2> ...] [--timeout <secs>] [--interval <secs>] [--any]
singl --json agents wait-all [--timeout <secs>] [--interval <secs>]
```

`get`/`list` JSON is a **compact** snapshot: `id`, `state`, `work_dir`,
`summary`, timestamps, `duration_secs`, `total_cost_usd`, `merge_result`.
`exit_code` appears **only** once the state is terminal — while an agent runs
the field is absent, never a lying `0`. The full task prompt (can be
kilobytes) is only included with `--full`; `get --last N` appends the last N
output entries (`output` has no `--last`; its flag is `--tail`). Output entries carry a `type` discriminator (`text | tool_use
| tool_result | system | error | result | user_input`, with `source` as a
legacy alias) plus `tool_name`/`tool_id`/`is_error` for tool events;
`output --tail N` keeps only the last N entries (applied after `--offset`).
An entry is not the raw event. Inline binary content (a screenshot a tool
read) is stored as a placeholder such as `[image, 412 KB]`; an entry over
256 KiB ends in a `[truncated: …]` marker (after 32 MiB of stored text, each
further entry is cut at 4 KiB); and an event line over 64 MiB is skipped, with
a `skipped an oversized event of N bytes` error entry. None of these stops the
agent. If its output can no longer be read at all, the agent ends `error` and
its process is stopped.

Keep your own per-agent output cursor and advance `--offset`.
The output stream includes the prompts: the initial task and every follow-up
appear as `user_input` entries (rendered `[prompt]`; very long prompts are
truncated with an explicit elision marker — `agents get` has the full task),
so the log reads as a complete conversation.

`agents wait` takes one or more ids (repeat `--id` or comma-separate); with
multiple ids `--any` returns as soon as the first agent finishes instead of
waiting for all of them. `wait-all` snapshots the currently active agents and
waits for those — agents spawned later don't extend the wait. Exit `0` only
when every waited agent ended `complete`; `1` on `error`/`killed` or timeout.

**Questions.** A `claude` or `herdr` agent has an `ask_questions` tool: when it
cannot proceed without a decision it asks the operator one or more questions
in a single call and stops. Its state becomes `blocked` (a queued task:
`waiting_human`) and stays that way — with no timeout, and without the wait
counting against `--timeout` — until **every** question of that call has an
answer. Then the agent gets the answers and carries on.

```
singl --json questions list                         # [{"id":"q7","agent_id":"...","text":"...","answered":false}, ...]
singl questions answer --id q7 --message "use the v2 endpoint"
singl queue answer --id <task-id> --message "..."   # same answer to every open question of that task
```

Answer what you can from the task you were given; pass anything else on to the
user rather than guessing — the agent asked because it could not decide alone.

`agents watch --id <id>` and `agents watch-all` stream live to stdout and **block
until the agent stops** — use them only when a human is watching; `queue wait`,
`agents wait` and `wait-all` are the non-streaming, `--json`-capable counterparts.

**5 — chat, correct, clear.**

```
singl agents input  --id <id> --message "..."       # non-blocking follow-up; works even after complete
singl agents chat   --id <id> --message "..."       # sends, then streams the reply (blocks)
singl agents kill   --id <id>                       # soft close: ends the turn, process stays alive for follow-ups
                                                     # (bare spawn only — on a queue-dispatched task the scheduler
                                                     # reaps this within one tick: process terminated. Its worktree,
                                                     # if any, is NOT — see the use_worktree note in step 2;
                                                     # use `queue cancel --id <task>` for a queued task instead)
singl agents remove --id <id>                       # terminates the process and drops the agent
singl --json agents resume --id <id> --message "..." # NEW agent seeded with the old one's history (crash recovery)
```

`agents input` is for correcting or unblocking the task the agent already has — it
is **not** a queue for the next task. Queueing unrelated work onto a running agent
produces one tangled diff across unrelated concerns that cannot be reviewed, landed
or reverted separately. New task ⇒ new agent.

"Clear a subagent" = `remove`, then `spawn` a fresh one on the same worktree.

**6 — land the work.** The daemon does the git plumbing; don't shell out to git.
By now the work is committed — by a flow's commit task or by the agent itself,
as its prompt told it to. You review the committed diff, push and open the MR;
you do not stage or commit. A leftover uncommitted change is a sign the agent
did not finish: send it back to an agent, do not commit it yourself.

```
singl --json diff branch      --repo <worktree> --base main --head feature/x   # the committed diff
singl --json diff workdir     --repo <worktree>     # should be empty: nothing left uncommitted
singl sync push               --repo <worktree>
singl --json mr title  --repo <worktree> --source feature/x --target main
singl --json mr create --repo <worktree> --source feature/x --target main --title "..." --desc "..."
```

`commit suggest` and `mr title/create` generate text with a cheap one-shot prompt on
the provider from `ai.provider` (claude, pi or herdr); all fall back to heuristics if
it fails. Under herdr, that one-shot and the smart-router classifier run in a
throwaway interactive claude in an hc terminal (`singularity herdr-oneshot`), never
through `claude --print`, which is refused on the Max-plan auth the herdr backend
exists for (`hc exec` has no terminal, so for claude it is print mode too). Each call
starts a whole claude, so it takes seconds, and a call with a short time limit can
fail on a slow start and use the heuristic. Only the unattended session behind
automatic rebase-conflict resolution runs on **pi** under herdr, so pi must be
installed and configured for that path. Reason: at its time limit the daemon
SIGKILLs the session process and runs `git rebase --abort`; an hc terminal belongs
to the hc server, so its claude would survive and go on editing the worktree. pi's
print mode dies with its process.

`ai.provider: herdr` also becomes the daemon's default agent backend
(internal/daemon/cmd.go via `BackendByName`). It runs interactive claude in a
**herdr core** terminal (`hc`, "terminals that stay alive"; not the older `herdr`
multiplexer, which singularity no longer uses). What to know:

- **requirements.** On the daemon's PATH: `claude`, and herdr core as `hc`, else
  `herdr-core`; override with `"ai": {"herdr_binary": "/path/to/hc"}` in
  `~/.config/singularity/config.json`. The daemon logs a startup warning when the
  backend is not ready (also when the default provider is claude or pi, for
  `--backend herdr`). An agent spawned then goes to `error` with the reason in its
  output. For the server the message names the fix: `hc server start` when it cannot
  be reached or started, `hc update` on a protocol generation mismatch.
- **the daemon starts hc.** hc starts its server on first use, and the server stays
  up. Where hc is installed, every daemon start uses it (the startup check and the
  orphan reaping), also with provider claude or pi. So a stopped server alone gives
  no warning: it is started. `hc server status` would start it too.
- **finding terminals.** The agent output shows `hc terminal: t14 (attach: hc attach
  t14)`. Terminals are named `singl-<agent id>` and labelled `singl=1`,
  `singl.agent`, `singl.workdir`, `singl.host`, `singl.driver` (owning process),
  `singl.workflow` when the agent has a workflow, and `where=singl <agent> · <dir>`
  (the column `hc ls` shows). `hc ls --label singl=1` lists them.
- **lifetime.** The terminal is killed and removed when the agent's process ends: on
  `agents remove`, terminate, timeout, daemon stop, a failed start, or claude exiting
  or the terminal being killed by hand (the agent then goes to `error`; noticed within
  about 5s). Terminals left by a SIGKILLed driver are reaped at daemon start (this
  needs hc, not claude) and before each herdr spawn. Only terminals on this machine
  with `singl=1` whose `singl.driver` process is gone are touched, never any other.
- **output** comes from claude's own session transcript, not from the terminal. The
  driver launches claude with a `--session-id` it chose and tails
  `~/.claude/projects/*/<session>.jsonl` while the turn runs, so `agents output`
  carries the same `text`/`tool_use`/`tool_result` entries the claude backend
  produces, live (every ~500ms; a record over 700KB is not shown, and an error entry says so). The agent
  record's session id is that claude session, so `claude --resume <id>` reopens it by
  hand. There is no screen fallback: a turn with no reply in the transcript shows an
  error entry that names `hc read <t> --lines 200`.
- **environment.** claude gets the hc server's environment, not the daemon's. The
  daemon's `PATH` and `CLAUDE_CONFIG_DIR` are passed on, and so is the agent's
  `BEADS_DIR` when it gets one (step 2c); claude's child-session variables
  (`CLAUDECODE`, `CLAUDE_CODE_CHILD_SESSION`, …) are blanked, because a claude
  that inherits them stops saving the transcript. `MCP_TOOL_TIMEOUT` is set so that
  claude never gives up on an `ask_questions` call. Other daemon variables do not
  reach claude. The daemon drops inherited `BEADS_DIR`, `BEADS_DB` and `BD_DB`
  from its own environment, but it cannot drop them from the hc server's: an hc
  server started from a shell that had one set hands it to every herdr agent
  (a `BEADS_DIR` pin replaces only `BEADS_DIR`).
- **trust dialog.** The driver marks the work dir trusted in claude's config before
  the start, and answers the dialog itself if it still appears. Any other blocked
  state at startup fails the spawn.
- **follow-ups steer.** `agents input` during a running turn types the message into
  that turn at once (hc waits about 3s of quiet, longer while a person who attached
  has an unfinished draft); claude takes it at its next step. A message that arrives
  when claude is not working (before the turn started or as it ended) is not typed
  then; it runs as the next prompt. A turn that succeeds reports **one** result,
  which also covers each follow-up that arrived before the driver reported it. A
  later follow-up starts a new turn. If hc gives no answer for a follow-up, an error
  entry says so and it is not sent again.
- **failed turn.** A follow-up that was not yet typed into claude does not run; an
  error entry says `follow-up not delivered` and quotes its start. One that the
  daemon accepted just before it saw the failure gets its own failed result with the
  same text. After a failed turn the driver sends claude no more prompts, so no
  later success can complete the agent or merge its worktree. This is also true for
  a soft-closed (`agents kill`) agent: its next input ends in `error`.
- **turn limit** is the agent's `--timeout`, else 30 minutes, for each result: a
  prompt, the follow-ups it covers, and any more work claude does before the result
  (also work that a person types into the attached terminal) share it. At the limit
  the driver interrupts claude (esc) and the turn fails. Time spent waiting for
  answers to `ask_questions` does not count. (`--timeout` also stays the limit for
  the whole agent, as on every backend.)
- **blocked.** A claude that stops at a permission prompt or a dialog of its own ends
  the turn as `error` (not so for `ask_questions`, see step 3, which waits; claude's
  own `AskUserQuestion` is switched off for it); the message names `hc attach <t>`.
  The terminal stays while the
  agent's process does, but an `error` agent takes no more `agents input`: use
  `agents resume` for a new agent.
- `--max-turns` has no effect (a warning says so): interactive claude has no turn cap.

`commit suggest`/`generate` use the staged diff and fall back to the unstaged
diff when nothing is staged, so they only fail when the working tree is fully
clean.

Forge credentials for `mr create` and `pipeline status` are resolved per host:
the gh CLI, glab's config file (`~/.config/glab-cli/config.yml`, per-host
`token:` entries — self-hosted GitLab instances work), the
GITHUB_TOKEN / GITLAB_TOKEN env vars, and finally `tea` for Gitea/Forgejo,
preferring whatever matches the repo's origin host. When nothing is found the
error lists every source checked and how to fix it.

**7 — clean up.** One command tears the whole workflow down: every repo's
worktree removed, local **and remote** feature branches deleted, workflow
dropped from persistence. Only run it after the MRs are merged (or the work is
abandoned) — the branch deletion is not undoable from here.

```
singl --json workflows remove --project proj-<key> --branch feature/x
```

Exit code `1` means some repos failed to clean up; the workflow stays tracked
with per-repo `error` fields — fix the cause and re-run, the command is
idempotent for the repos that already cleaned.

## Command surface

| Noun | Verbs | Key flags |
|---|---|---|
| `status` | — | — |
| `questions` | list answer | `--agent` (list) `--id` `--message` (answer) |
| `queue` | add list show graph wait cancel retry answer pause resume queues remove | `--file` `--workdir` `--prompt` `--bead` `--project` `--repo` (with `--bead`) `--title` `--after` `--queue` `--id` `--state` `--message` `--model` `--effort` `--timeout` `--interval` `--backend` `--use-worktree` `--context-file` `--allowed-tools` `--max-retries` `--on-failure` `--priority` `--smart-route` `--no-smart-route` |
| `agents` | list get spawn resume kill remove output input wait wait-all watch watch-all chat stats | `--id` `--workdir` `--prompt` `--message` `--offset` `--tail` (`output`) `--last` (`get` only) `--full` `--model` `--effort` `--smart-route` `--max-turns` `--timeout` `--interval` `--any` `--backend` |
| `flow` | start continue list show tree wait cancel remove | `--workdir` `--prompt` `--jira` `--bead` `--project` `--repo` (with `--bead`) `--review-prompt` `--max-rounds` `--rounds` (continue: extra rounds, default 3) `--title` `--id` `--state` `--model` `--effort` `--timeout` `--interval` `--backend` `--context-file` `--allowed-tools` `--reviewer-model` `--reviewer-effort` `--smart-route` `--no-smart-route` (no `--use-worktree`; `--max-retries` is rejected) |
| `project` | list status load info refresh update branch-check context workflows | `--name` (load) `--project` (handle) `--branch` `--dir` (update) |
| `workflows` | list create remove discover | `--project` `--branch` `--base-dir` `--base origin\|local` (create makes a worktree per repo, `--base local` cuts from the local default branch; remove tears the whole workflow down) |
| `branches` | list checkout create delete head compare | `--repo` `--branch` `--start-point` `--base` `--head` `--force` |
| `diff` | workdir branch file staged unstaged merge-base all-repos | `--repo` `--base` `--head` `--file` `--project` |
| `commit` | suggest generate stage create files diff file-diff cherry-pick reset amend | `--repo` `--hash` `--file` (repeatable) `--all` `--message` `--mode soft\|mixed\|hard` |
| `mr` | title desc create cli | `--repo` `--source` `--target` `--title` `--desc` `--reviewers` `--base` |
| `sync` | fetch pull push pull-rebase set-upstream upstream-status last-fetch all | `--repo` `--remote` `--force` `--project` |
| `rebase` | plan status continue skip abort onto-main todo context | `--repo` `--base` `--current` `--main` `--conflicts` |
| `stash` | list get create apply pop drop clear list-all all apply-all | `--repo` `--index` `--message` `--untracked` `--pop` `--project` |
| `repos` | info open find | `--repo` `--path` |
| `pipeline` | status | `--repo` `--branch` |
| `forge` | info auth provider | `--repo` |
| `jira` | search get mine create update comment link ai | `--jql` `--key` `--project` `--type` `--summary` `--desc` `--field` `--value` `--body` `--from` `--to` |
| `jira ai` | refine stories review | `--key` `--repo` `--focus` `--instruction` `--project` |
| `feature` | start flow wait status list land abandon | `--project` `--repo` `--target` `--branch` `--base-dir` `--rules-file` `--no-overlap` (start) `--run` (all but start, list) `--beads` `--update` `--prompt` `--workdir` and the other `flow start` flags except `--jira` `--bead` (flow) `--timeout` `--interval` (wait) `--state` (list) `--dry-run` `--keep-workflow` `--no-check` `--no-wait` (land) `--remove-workflow` (abandon) |
| `beads` | list ready show create update close comment dep status install init | `--project` `--repo` `--id` `--status` `--priority` `--label` `--assignee` `--limit` `--title` `--description` `--type` `--labels` `--deps` `--repo-name` `--reason` `--force` `--body` `--on` `--prefix` `--viewer` `--run` (`dep add`, `dep remove`) |

Streaming (blocking) commands: `agents watch`, `agents watch-all`, `agents chat`,
`sync fetch|pull|push|pull-rebase|all`, `workflows discover`. They reject `--json`.
`queue wait`, `flow wait`, `agents wait` and `agents wait-all` block too, but
poll instead of stream and fully support `--json` — they are the scripted
counterparts of watch/watch-all.

<!-- gitea-forge -->
The forge layer drives **github** (`gh`), **gitlab** (`glab`) and **gitea**/Forgejo (`tea`).
Provider is detected from the origin URL; for a self-hosted instance on a neutral domain,
pin it with `git config singularity.forge gitea` (or `SINGULARITY_FORGE=gitea`).
`singl --json forge provider --repo <path>` reports whether the CLI is installed and logged
in for that host, and prints the exact `tea logins add` command when it is not.
On Gitea, `pipeline status` combines the commit statuses of the branch head (all triggers,
including `pull_request` runs, plus external CI). The head is the one on the server, or
`origin/<branch>` when the server no longer has the branch. `status` is `failed` if any
job failed, errored or warned, else `pending` (queued and running alike) if any is
unfinished, else `success`; skipped jobs are ignored unless all were skipped (`skipped`).
`pipeline.jobs` has one entry per status context. No statuses means `has_pipeline: false`.
<!-- /gitea-forge -->

## Orchestration rules

- Prefer `queue add` over `agents spawn`. Capacity is backpressure for queued
  work: a task waits for a free slot instead of failing, so you do not check
  `agents stats` first and do not handle an agent-limit error. Only a bare
  `agents spawn` still fails once the pool's hard cap is reached.
- Subagents inherit **nothing** from your context. Put everything in `--prompt`:
  absolute paths, the definition of done, "commit your work on the current
  branch (descriptive message, no push, never `--no-verify`) and report the
  hash", and "report a summary of what changed". A flow's steps are the
  exception — its own commit task commits (step 2b).
- Start every piece of work with a workflow, not a bare worktree — a project's
  repos must be isolated together or the branch cannot be landed as one change.
- Prefer several small scoped agents over one broad one; when a change spans repos,
  one agent per repo worktree, all inside the same workflow.
- One discrete task = one queued task. Decide *before* submitting whether tasks
  must be isolated (unrelated work ⇒ one workflow each) or should collaborate
  inside one workflow (same change ⇒ separate repo worktrees). Two tasks in the
  same directory are serialised by the scheduler rather than rejected, so this is
  now about reviewability, not corruption — unless you set `use_worktree`, which
  gives each task its own worktree and lifts the serialisation.
- Never use `agents input` to hand an agent a second, unrelated task — spawn a new one.
- **Aim a flow at a workflow worktree, never the live checkout.** A flow runs
  every round of every agent in the one `--workdir` you gave it, with worktree
  isolation refused, so it will happily rewrite the tree the user is sitting in.
  `workflows create` first, then `flow start --workdir <that worktree>`.
- Debug a flow through its queue, not by guessing: `singl queue list --queue
  flow-<id>` shows the round's two tasks and their states, `singl flow tree
  --id <id>` joins them to their agents, and `singl agents output --id
  <agent_id> --offset <n>` is the transcript. `flow show --id <id>` has the
  verdicts and findings.
- **Never `agents input` a flow's agent.** The fix round *is* the correction
  mechanism: the reviewer's findings are fed to the next round's fixer
  automatically. Steering a step by hand puts work into the tree that no
  verdict accounts for — and the agent is terminated the moment its task
  settles anyway, exactly as for any queued task. If the flow is heading the
  wrong way, `flow cancel` it and start a better-specified one.
- Too big for one agent? Declare the steps as one DAG with `queue add --file`
  and let `after` sequence them — that is what the queue is for. Reserve
  "review the diff, then submit the next task" for steps whose *shape* depends on
  what the previous one produced; parallelise independent work across workflows.
- Always pass a timeout for unattended work — `opts.timeout_secs` per task and
  `queue wait --timeout` on the wait; a runaway agent otherwise runs forever.
- `queue wait --queue <id> --timeout <secs>` is the preferred way to block on
  unattended work (`watch` is for humans). Do **not** poll `queue list` or
  `agents get` in a loop for terminal state: the wait already does that
  daemon-side and its exit code is the verdict — `0` drained clean, `1` something
  failed or the timeout expired.
- After a wait settles, read the outcome from `queue list --state failed,skipped`
  and the transcripts from `agents output --id <task's agent_id> --offset <n>`.
- Review a subagent's committed diff yourself (`diff branch`, `git show`)
  before pushing it. You never commit on an agent's behalf: if the diff is
  wrong, a fix goes through an agent (or a flow), not an amend by hand.
- Never `remove` an agent you still want to talk to — `kill` keeps it addressable.
  That only holds for a bare `agents spawn`: killing a queue-dispatched task's
  agent gets it reaped by the scheduler (process terminated — its worktree is
  not, see the use_worktree note in step 2) within one tick, so it is no more
  addressable afterwards than `remove` would leave it. Use `queue cancel --id
  <task>` to stop a queued task.
- Do not edit source files yourself. Anything that changes a working tree's
  content goes through an agent — including a one-line config flip or a
  mechanical rename across files. "It's only one line" is exactly how an
  orchestrator ends up with an untracked, unreviewed diff no task accounts for.
- The TUI has a **Beads view** for the selected project — `F9` in repo mode,
  `F10` in project mode when its beads are `ready`, and always under `g`, `i`:
  `j`/`k` move, `enter` details, `f` open/ready/all, `r` refresh, `v` opens
  `bv`, `i` offers install or init behind a confirmation showing the exact
  command. Above the issues it lists the project's **feature runs** (id,
  state, target, `done/total` and what the rest of the scope does, branch,
  `▶` the live flow; ended runs only with the filter `all`); `j`/`k` move
  over the runs and the issues as one list. `enter` on a run shows what
  `feature status` shows: the next command (shown, never run), the last land
  with its outcome and reason, the graph in layers with state icons, the
  flows and the scope changes. `a` jumps to the run's live flow in the Flows
  view (in the detail: its last flow when none is live), `A` to that flow's
  newest agent. An issue that a run holds shows `fr2·on-branch`,
  `fr2·in-flow`, …. The view starts, lands and abandons nothing: that is the
  CLI's (`singl feature …`).
- The TUI has a **Flows view** — `F6` in repo mode, `F7` in project mode (it sits
  right after Agents) — with the flow list on the left and the selected flow's
  round/step tree on the right: `tab` switches pane, `j`/`k` and arrows move,
  `l`/`enter` expand, `h` collapse, `n` starts a flow (workflow, goal, review
  focus, max rounds), `C` continues a `rejected`/`errored`/`cancelled` flow
  with more rounds (it shows the new cap and the round it resumes at; on an
  accepted or still-running flow it says why instead), `c` cancels behind a
  confirm, `a` opens the selected step's agent in the Agents view, `r`
  refreshes, `/` filters.
- What you *do* touch directly, and nothing beyond it: the git plumbing for
  landing (`sync push`, `mr create`, `workflows create|remove`), reading files
  and read-only commands to decide what to delegate, and reviewing diffs.
  Committing is not on that list — it belongs to agents (a flow's commit task,
  or the agent's own prompt).
- This is context discipline, not ceremony: you hold the plan and the state of
  the fleet, agents hold the implementation detail. Every file you edit yourself
  is detail you loaded instead of overview you exist to keep.
- **Address beads by project, always.** Pass `--project <handle>` (or `--repo
  <abs path>`) to every `singl beads` verb and to `flow start --bead` /
  `queue add --bead`; never rely on cwd, never `cd` somewhere to run a beads
  command, and never run raw `bd` yourself — raw `bd` is for spawned agents
  inside their own worktree, where it resolves to their project
  automatically. One orchestrator drives many projects at once, and its cwd
  says nothing about which project it means.
<!-- beads-rules -->

## Known gaps in this build

- Context-file injection and allowed-tool restriction are now reachable:
  `queue add --context-file <p> --allowed-tools a,b` (or `opts.context_files` /
  `opts.allowed_tools` in a `--file` document). `agents spawn` still does not
  expose them, so use the queue when a task needs either.
- `queue add` does not expose `--max-turns` as a flag; set `opts.max_turns` in
  a `--file` document instead. (`--smart-route`/`--no-smart-route` are exposed,
  and routing is on by default just as it is for `agents spawn` — in a `--file`
  document set `"smart_route": false` per task to opt out.)
- Only `claude` and `herdr` agents can ask questions: the `ask_questions` tool
  is an MCP server and `pi` ships without MCP. A stuck `pi` agent shows up as a
  task still `running`, which is what `opts.timeout_secs` is for.
- `agents wait` does not return for a `blocked` agent — blocked is not a
  terminal state. Use `queue wait`, which does return early, or check
  `questions list` when a wait runs long.
- **Flows have no cost cap.** N rounds is roughly 2N agents, and nothing
  aggregates their `TotalCostUSD` — not `flow show`, not `flow list`. The only
  bounds are `--max-rounds` (1..20, default 3) and the per-step
  `--timeout`/`opts.timeout_secs`. Set both, deliberately, before you start one.
  `flow continue` raises the cap on purpose, so it buys roughly 2 more agents
  per round asked for, with the 20-round ceiling as the only hard stop — a
  number to choose, not to default past.
- **Nothing stops a reviewer rejecting cosmetically until the cap.** There is no
  daemon-side "good enough" rule — that would be the fail-open the verdict
  design refuses — so the cap is the whole convergence guarantee and `rejected`
  is a first-class outcome, not an error. Narrow the reviewer with
  `--review-prompt` if you see a flow burning rounds on style; the cap itself is
  yours to raise with `flow continue` when the findings say the work is
  converging, which is a judgement no daemon-side rule makes for you.
- **herdr agents run on this machine only.** `hc --on <machine>` is not wired up.
  The driver's run request has a field for it, but output would also need the remote
  transcript, and the reaper skips other machines' terminals.
- **herdr terminals have no flow id label.** An agent knows its workflow
  (`singl.workflow`), not the flow or queue task that spawned it.
- **A flow step that asks a question just waits.** Its task turns
  `waiting_human` and the flow stays where it is until the question is answered
  (`questions list`, or `queue wait --queue flow-<id>`, which returns early for
  it); `flow wait` itself does not report it.
- **`flow start --max-retries N` exits `2`.** The flag is registered only so it
  can say why: no per-task retry count reaches the daemon for a flow. Use
  `--timeout` for a step and `--max-rounds` for the flow.
- `use_worktree` worktrees are never reclaimed automatically — see step 2.
  `agents remove`, `queue cancel`, a completed task and `daemon stop` all end
  the agent's process but leave its checkout and branch on disk. Clean them
  up yourself with the TUI's Worktrees view or `git worktree remove`/`prune`.

- **Beads gaps.** "A new commit" means: a repository in the work directory
  gained a commit between the start of the work (a flow's start, a queued
  task's first agent) and its end. The close reason names the newest such
  commit (in a workflow directory: one for each repo that gained one). It does
  not prove who made the commit: anything else committed in the same directory
  meanwhile counts, and a commit step that left changes uncommitted after an earlier round had
  committed still closes the bead. A held bead (no new commit, or bd refused
  the close) is only reported again after another ending, such as a
  `queue retry`. Other `bd` failures during the lifecycle are retried with a
  growing delay and only logged by the daemon.
- Only open `blocks` / `conditional-blocks` dependencies are refused at start.
  An epic with open children is accepted; bd then refuses the close, which the
  comment on the bead reports.
- In the TUI, a project without a daemon handle (found from a path, not
  configured) has no project-wide beads: the Beads view shows the selected
  repository and follows `[` / `]`.
- The daemon claims and closes beads as the actor `singularity`, and bd
  refuses to let anyone else close or reassign such an `in_progress` bead:
  use `beads close --force` to close one by hand.
- `flow remove` is refused while an accepted `--bead` flow's commit task is
  still live. Removing any other finished flow, or a queue, before the daemon
  has reported on its bead (normally within seconds) drops that report.
- Only agents dispatched through the queue (flow steps included) get the
  beads paragraph and `BEADS_DIR`. A bare `agents spawn` or `agents resume`
  does not; from a worktree its `bd` still finds the main repository's beads,
  but not a project-root `.beads` above the repo. The paragraph is added when
  the task is dispatched, so `queue show` does not list it in the prompt.
- `beads install` and the TUI's install action run on the client's host. With
  a remote daemon they do not install on the daemon's host.

## Improving the tool

Run `singl prime --debug` to get the self-improvement primer: it locates the
singularity source in the project list and explains the fix → rebuild →
daemon-restart loop, so friction you hit with `singl` can be fixed in `singl`.
