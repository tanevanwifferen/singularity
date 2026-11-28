# Plan: beads feature runs

Status: **proposal, for the owner's approval.** No code is written yet.

Code references (`file:line`) are to local `master` at `6a8d401`. That is the
first commit that has the beads code. This branch (`feat/beads-features`) was
cut from `origin/master` (`be9c7cf`), which does not have it yet. The bd
behaviour is from bd 1.3.4 (`7ef2fd05e`), tested in a throwaway repo. The
commands and their output are in Appendix A.

## 1. Summary

- A **feature run** is a daemon object. It binds one target bead (usually an
  epic) to one workflow (one branch, one worktree per repo). Its scope is the
  target plus every bead the target needs, directly or transitively.
- The **orchestrator** (a Claude session that uses the singularity skill)
  reads the graph, splits it into flows, and orders the flows. The **daemon**
  keeps the facts: scope, per-bead state, claims, commits, land steps. It does
  no planning.
- Beads finished on the branch stay `in_progress` in bd, held by
  `singularity`, with the label `singl:on-branch` and `singl.*` metadata. They
  close only when the feature lands. bd then sees them as done, and not before.
- New commands: `singl beads graph` (read-only, the first milestone), and a new
  noun `singl feature` with `start`, `flow`, `status`, `wait`, `land`,
  `abandon` and `list`.
- The land step updates the branch from the default branch, runs the
  project's pre-land hooks and check command on the merged tree, merges once,
  closes the beads in dependency order, and removes the workflow. By default the
  run stops at `ready_to_land` and a person or the orchestrator starts the land.

## 2. Concepts and state

### 2.1 The feature run record

The daemon stores each run as one JSON file in `<state-dir>/runs/<id>.json`.
This is the same pattern as flows (`internal/daemon/paths.go:22`, one file per
flow). Run IDs are `fr1`, `fr2`, … (`r<N>` is already used for flow rounds,
for example `f3 r2 commit`).

| Field | Meaning |
|---|---|
| `id`, `project`, `target` | Run id, project handle, target bead id |
| `beads_dir` | The bd workspace of the target. It is fixed at start, as flows fix it (`internal/flow/flow.go:244`) |
| `branch`, `workflow_dir` | The workflow that holds the run. The workflow is created by `feature start` |
| `base` | Per repo: the ref and commit the branch was cut from |
| `slot` | Runtime slot index (§5.3), or null |
| `state` | Run state (§2.5) |
| `beads` | Per bead: `state`, `flow`, `commits` (per repo), `prior` (the status and assignee before the claim, for release), `added_at`, `added_by` (`start` or `sweep`) |
| `flows` | The ids of the flows of this run, in order |
| `scope_log` | Beads that joined or left the scope after start, each with a time stamp |
| `rules` | Run-level house rules text (§5.2), if given at start |
| `land` | The last land attempt: per-repo result, closed beads, errors |

### 2.2 Scope: which beads are in the graph

The scope is the target, plus every bead reached from it by these edges:

| Edge in bd | Followed? | Why |
|---|---|---|
| X `blocks`/`conditional-blocks`/`waits-for` Y (Y needs X) | yes, from Y to X | X is needed |
| parent-child, from an epic to its children | yes, from the parent down | An epic needs its children |
| parent-child, from a child up to its parent | **no** | In bd, a child lists its parent as a dependency (Appendix A.3). If we followed this edge, a child target would pull in its whole epic. |
| `related`, `discovered-from`, `tracks`, `caused-by`, `validates`, `supersedes` | no | These edges do not schedule work |

bd has no command that returns this set. `bd graph <epic>` returns the whole
connected component, so it also includes beads that *depend on* the graph
(A.4). `bd dep tree` goes up through parent-child links and gives nothing below
an epic (A.5). For this reason the daemon reads all issues and edges with one
call, `bd list --all --json --limit 0` (edges come in the `issue_id/depends_on_id/type`
form, A.3, decoded by `internal/beads/types.go:71`). Then it computes the
closure in Go. A cycle inside the scope is an error, and the error names the
cycle.

bd workspaces are separate databases. When a project has one `.beads` for each
repo (`internal/beads/resolve.go:152`), the scope stays inside the target's
workspace. Cross-workspace `external:` dependencies are listed as warnings and
are not followed.

### 2.3 Frozen or live graph: **live, with a log**

Decision 6 needs a blocking review finding to *join* the graph while the run
is active. A frozen graph cannot do that. So the scope is computed again from
bd on every `status`, every `flow` start, every land, and on a 30 s sweep (the
same cadence as the bead lifecycle, `internal/beadsync/lifecycle.go:62`).
Changes are not silent:

| Change | Effect |
|---|---|
| A bead enters the scope | It is claimed at the next sweep, like the beads at start (§2.7). A `scope_log` entry is added with `added`. `status` shows it under `added since start`. |
| A bead that is not started leaves the scope | Its claim is released (its prior status and assignee are restored). A `scope_log` entry is added with `removed`. |
| A bead that is `done_on_branch` leaves the scope | It stays in the run with the note `carried`. Its commit is on the branch, so it lands with the branch. |
| The graph changes while a flow runs | The flow keeps the bead set it started with. The change applies to the next flow. |
| A cycle appears | The sweep records `scope_error`. `feature flow` and `land` are refused until the cycle is fixed. |

### 2.4 Per-bead state inside a run

The state is calculated from the run record and the bd data. Only
`in_flow`, `done_on_branch`, `failed` and `landed` are stored. The other
states come from the graph.

| State | Meaning | bd status (assignee) |
|---|---|---|
| `closed` | It was already closed before the run (or it closed outside the run). Nothing to do. | closed |
| `waiting` | At least one needed bead is not yet `done_on_branch`/`closed`/`landed` | in_progress (singularity) |
| `ready` | All needed beads are done. A flow can take it. | in_progress (singularity) |
| `needs_decision` | Type `decision`, open. Only the owner closes it (§6d) | open, not claimed |
| `in_flow` | It is in a live flow of this run (the `flow` field gives the flow id) | in_progress (singularity) |
| `done_on_branch` | Accepted and committed on the branch (`commits` gives the commit per repo) | in_progress (singularity), label `singl:on-branch` |
| `failed` | Its flow ended `rejected`/`errored`/`cancelled` | in_progress (singularity), with a comment |
| `blocked_by_run` | Another active run holds it (`held_by: {"run":"fr1"}`) | in_progress (singularity), `singl.run=fr1` |
| `held` | Another actor holds it (`held_by: {"actor":"alice"}`) | in_progress (alice) |
| `landed` | Closed by this run's land step | closed |

Transitions:

```
(start / enters scope) ──claim──► waiting | ready
waiting ──last needed bead done──► ready
ready ──feature flow──► in_flow
in_flow ──flow accepted, commit done, reviewer "met"──► done_on_branch
in_flow ──flow accepted, reviewer "not_attempted"──► ready        (comment on bead)
in_flow ──flow rejected/errored/cancelled──► failed
failed ──flow continue──► in_flow
done_on_branch ──land──► landed
blocked_by_run / held ──holder releases or lands──► waiting | ready | closed
needs_decision ──owner closes the decision bead──► closed
any claimed state ──abandon──► released (prior status restored; done work is noted in a comment)
```

An epic target has no flow of its own. It moves to `done_on_branch` when all
its scope is `done_on_branch`/`closed`. A non-epic target needs a flow, like
any other bead.

### 2.5 Run states

| State | Meaning | Set by |
|---|---|---|
| `active` | Work remains, and some bead is `ready` or `in_flow` | sweep |
| `waiting` | Nothing is ready and nothing is in a flow. Some bead waits for a decision or for another run. | sweep |
| `stopped` | Nothing is ready and nothing is in a flow, and the target cannot be reached because a bead is `failed`. The branch is kept. (Decision 8.) | sweep |
| `ready_to_land` | The target is `done_on_branch` | sweep |
| `landing` | A land is running. The project land lock is held. | `feature land` |
| `land_failed` | The last land stopped: conflict, hook, check or merge failure. Nothing was merged in a repo that reports `merged: false`. | `feature land` |
| `landed` | Merged. Beads are closed. Terminal. | `feature land` |
| `abandoned` | Claims are released. Terminal. | `feature abandon` |

```
active ⇄ waiting          (decision closed, other run landed, or bead added/removed)
active → stopped          (last runnable work failed)       stopped → active  (flow continue)
active → ready_to_land    → landing → landed
                                    → land_failed → landing (retry) | active (fix flow started)
any non-terminal → abandoned
```

`stopped` is a fact, not a decision. The orchestrator reads it and reports to
the owner.

### 2.6 How "done on the branch" is recorded in bd

The beads database is not on the git branch. It is a Dolt database in
`.beads/` and git ignores it (A.10). A worktree always uses its main repo's
database (`internal/beads/resolve.go:54`). So every run and every person sees
the same bead state, and "done on branch X" must be written into bd
explicitly. Options, tested on bd 1.3.4:

| Option | Dependents in bd | Visible to bd users | Protected from others | Verdict |
|---|---|---|---|---|
| **A. Close it, with a label or metadata** | Unblocked at once (only `closed` unblocks). `bd ready` offers them to everyone. | yes | no | **Breaks decision 5.** Other runs would see the bead as available. |
| **B. Custom status `on_branch`** (`status.custom`) | Still blocked. This is true for category `wip` and also for category `done` (A.7). | yes, as its own status | no special guard | We must write `status.custom` into the owner's bd config (singularity never changes bd setup unasked, prime.md:450). With category `done`, the bead also disappears from the default `bd list`. No gain over C. |
| **C. Keep `in_progress`, assignee `singularity`, label `singl:on-branch`, metadata `singl.run`, `singl.branch`, `singl.state`, `singl.commits`** | Still blocked (A.6) | yes: `bd show`, `bd list --label singl:on-branch`, `bd list --metadata-field singl.run=fr2` (A.8) | yes. bd refuses to let another actor close or reassign it (A.9). | **Recommended** |
| D. A Dolt branch of the beads DB per run | — | no | — | Rejected: bd branches are for federation. A person running bd sees `main`. This adds a second branching model. |

**Recommendation: C.** It uses only plain bd fields. It needs no bd config
change. It keeps `bd ready` correct for everyone, and bd itself protects the
claim. A comment on the bead ("done on branch `feat/x` in feature run fr2,
commit `api@1a2b3c4`; closes when the feature lands") tells a person why the
bead is still `in_progress`. The claim does not use `bd update --claim`, as
today (`internal/beads/commands.go:189-196`). `--claim` takes a 5-minute lease
that `bd reclaim` gives back (A.11), and runs last for days.

### 2.7 Claims and overlaps

- `feature start` claims every open, unheld bead in scope: `in_progress`,
  assignee `singularity`, metadata `singl.run=<id>`, `singl.state=queued`,
  `singl.branch=<branch>`. The prior status and assignee are stored in the run
  record, so a release can restore them. Decision beads are not claimed.
- Why claim at start and not at flow start: decision 5 says "first run that
  claims it". If we claim at start, ownership is known as soon as a run exists,
  and the graph of a second run shows the overlap before that run starts.
- A bead claimed by another run is `blocked_by_run` here. The daemon never
  takes it over. The orchestrator works on the rest. Or the owner moves the
  shared bead into a small feature of its own (`feature start --target
  <shared-bead>`) and lands it first.
- `feature start` is refused (`CONFLICT`) when the **target** is held by
  another run. Overlaps lower in the graph are allowed and reported. Use
  `--no-overlap` to refuse them too.

## 3. Commands

All commands follow the output contract in prime.md (markdown by default,
`--json` everywhere, exit `0`/`1`/`2`). They take `--project <handle>` (or
`--repo <abs path>`) and never resolve from the cwd, the same rule the beads
verbs have (prime.md:371). Every JSON answer carries `project`, `beads_dir`
and `resolved_from`, as the beads verbs do.

### 3.1 `singl beads graph`

```
singl beads graph --project proj-px --id px-e1 [--json] [--all-states] [--depth N]
```

The command is read-only and works without a run. It shows the scope of §2.2
in layers. Layer 0 has the beads with no unfinished needed bead. Layer N
needs something in layer N−1. Beads in one layer could be grouped. Closed
beads are hidden unless `--all-states` is given. Exit `0` on success, `1` on a
bd failure or a cycle (the error names the cycle), `2` on usage.

Markdown:

```
proj-px · px-e1 Export reports (epic) · 9 beads · run: none
Overlaps: px-a4 is held by run fr1 (feat/roles, in_flow)
Decisions open: px-d1

L0  ○ px-e1.1  P1 task      Add reports table migration          [migration]
    ○ px-c9    P2 chore     Upgrade csv library                  (outside the epic)
    ◆ px-d1    P1 decision  Decide CSV delimiter and encoding    needs_decision
L1  ○ px-e1.2  P2 task      Report repository layer              ← px-e1.1
    ○ px-e1.3  P2 task      CSV writer                           ← px-c9, px-d1
L2  ○ px-e1.4  P1 task      Export API endpoint                  ← px-e1.2, px-e1.3
L3  ○ px-e1.5  P2 task      Permission check on export           ← px-e1.4, px-a4 [fr1]
    ○ px-e1.6  P3 task      Docs and config flag                 ← px-e1.4
L4  ○ px-e1    P1 epic      Export reports                       ← children
```

JSON:

```json
{
  "project": "proj-px", "beads_dir": "/home/me/code/px/.beads", "resolved_from": "flag",
  "target": "px-e1",
  "run": null,
  "beads": [
    {"id": "px-e1.1", "title": "Add reports table migration", "type": "task", "priority": 1,
     "status": "open", "assignee": "", "labels": ["migration"],
     "state": "ready", "layer": 0, "via": "child",
     "needs": [], "needed_by": ["px-e1.2"], "held_by": null},
    {"id": "px-e1.5", "title": "Permission check on export", "type": "task", "priority": 2,
     "status": "open", "assignee": "", "labels": [],
     "state": "blocked_by_run", "layer": 3, "via": "child",
     "needs": ["px-e1.4", "px-a4"], "needed_by": ["px-e1"],
     "held_by": {"run": "fr1", "bead": "px-a4"}}
  ],
  "layers": [["px-c9", "px-d1", "px-e1.1"], ["px-e1.2", "px-e1.3"], ["px-e1.4"],
             ["px-e1.5", "px-e1.6"], ["px-e1"]],
  "edges": [{"from": "px-e1.2", "needs": "px-e1.1", "type": "blocks"}],
  "overlaps": [{"bead": "px-a4", "run": "fr1", "branch": "feat/roles", "state": "in_flow"}],
  "warnings": [{"code": "decision_open", "bead": "px-d1",
                "detail": "px-e1.3 waits for the owner to close decision px-d1"}],
  "counts": {"total": 9, "ready": 2, "waiting": 4, "needs_decision": 1,
             "blocked_by_run": 1, "closed": 0}
}
```

`via` is `target`, `child` or `dependency`. Overlaps are found by reading the
`singl.run` metadata of beads in scope and comparing it with the active runs.
When a run is given (§3.4), `state` uses the run's own states.

### 3.2 `singl feature start`

```
singl --json feature start --project proj-px --target px-e1 \
  [--branch feat/px-e1-export-reports] [--base-dir DIR] [--rules-file PATH] [--no-overlap]
```

The command runs `workflows create` for the branch (the default name comes
from `branch_template`, §5). Then it claims the scope (§2.7), allocates a
runtime slot, runs `runtime.setup` if configured, and stores the run.
Workflow create keeps its rules: it refuses a branch that exists
(`internal/project/workflow_branch.go:50`), and it fetches the default branch
first (`internal/project/workflow.go:503-510`).

```json
{"run": {"id": "fr2", "project": "proj-px", "target": "px-e1", "state": "active",
         "branch": "feat/px-e1-export-reports",
         "workflow_dir": "/home/me/.worktrees/px/feat-px-e1-export-reports",
         "slot": 1,
         "base": {"api": {"ref": "main", "commit": "9f1c2e0"}, "web": {"ref": "main", "commit": "44ab01d"}}},
 "claimed": ["px-c9", "px-e1", "px-e1.1", "px-e1.2", "px-e1.3", "px-e1.4", "px-e1.5", "px-e1.6"],
 "not_claimed": [{"bead": "px-d1", "why": "decision"}, {"bead": "px-a4", "why": "held by run fr1"}],
 "warnings": []}
```

Errors: target closed, or target held by another run → `CONFLICT`, exit `1`.
No runtime slot free → `CONFLICT`, exit `1`, naming the runs that hold the slots.
Branch exists → `CONFLICT` (from workflow create). Beads not ready → exit `1`
with the next command. If a claim fails part-way, all claims made so far are
released and the workflow is removed, so a failed start leaves nothing behind
(the same rule as `claimBeads`, `internal/service/local/bead_start.go:99-111`).

### 3.3 `singl feature flow` — one flow for several beads

```
singl --json feature flow --run fr2 --beads px-e1.5,px-e1.6 \
  [--prompt "extra instructions"] [--review-prompt ...] [--max-rounds 3] \
  [--effort ...] [--timeout 1800] [--workdir <dir inside the workflow>] [all other flow start flags]
```

Checks (each failure gives `CONFLICT` or `BAD_REQUEST`, exit `1`, and starts nothing):

- The run is `active` (or `stopped`/`land_failed` for a fix flow).
- No other flow of this run is live. This is decision 4, enforced by the daemon.
- Each bead is `ready`, or it needs only beads that are done or in the same
  `--beads` set. A bead that is `needs_decision`, `blocked_by_run`, `held`,
  `in_flow` or `done_on_branch` is refused, and the error names its state.
- The `--workdir` is the workflow dir (the default) or a directory inside it.

The flow is a normal flow (`internal/flow/manager.go:230`). It gets new fields
`run_id` and `bead_ids` (the existing `bead_id` stays for single-bead flows,
`internal/flow/flow.go:241`). The goal is built by the daemon:

```
Feature run fr2 — branch feat/px-e1-export-reports — target px-e1 "Export reports".
This flow implements 2 beads. Do all of them; do nothing else of the feature.

# Bead px-e1.5
<GoalFromBead output: title, type, description, acceptance criteria, design, notes, depends on>

# Bead px-e1.6
<GoalFromBead output>

## Already on this branch (do not redo)
- px-e1.1 Add reports table migration — api@1a2b3c4
- px-e1.4 Export API endpoint — api@77d0e21, web@0c9a5b2

## Not in this flow
The other beads of the feature are done in later flows: px-e1.3 (CSV writer).
If your work needs them, stop and ask (ask_questions); do not implement them.

## House rules
<project house_rules> <run rules> (later sections win on conflict)

## Extra instructions
<--prompt>
```

`GoalFromBead` (`internal/flow/bead_goal.go:17`) is reused for each section.
The reviewer prompt (`internal/flow/prompt.go:107`) gets one more required
verdict field:

```json
{"verdict": "accept", "summary": "...", "findings": [],
 "beads": [{"id": "px-e1.5", "result": "met"},
           {"id": "px-e1.6", "result": "not_attempted", "detail": "no docs change in the tree"}]}
```

`result` is `met`, `not_met` or `not_attempted`. The daemon rules follow the
fail-closed rule that verdicts already have (prompt.go:174-177):

| Verdict | Per-bead results | Flow outcome | Beads |
|---|---|---|---|
| accept | all `met` | accepted | all → `done_on_branch` after the commit task |
| accept | some `not_attempted`, no `not_met`, at least one `met` | accepted ("partial") | `met` → `done_on_branch`. `not_attempted` → back to `ready`, with a comment. |
| accept | any `not_met`, or a bead is missing from `beads` | **read as reject**, with a synthetic `major` finding for each such bead | the round continues as a reject |
| accept | all `not_attempted` | read as reject ("nothing done") | — |
| reject | any | rejected round, as today | — |

So the case "the reviewer accepts but one bead's acceptance criteria were not
met" never commits half-done work as if it were done. Work that is correct
but does not attempt a bead can still be committed. The orchestrator then sees
that bead `ready` again.

The response is the flow record (as for `flow start`), with `run_id` and `bead_ids`.

### 3.4 `singl feature status`

```
singl feature status --run fr2 [--json]
```

This is the graph of §3.1, with the run's own states, plus the run fields:

```json
{"run": {"id": "fr2", "state": "active", "target": "px-e1", "branch": "feat/px-e1-export-reports",
         "slot": 1, "default_moved": {"api": 3, "web": 0}},
 "beads": [{"id": "px-e1.1", "state": "done_on_branch", "flow": "f41",
            "commits": {"api": "1a2b3c4"}, "layer": 0}],
 "flows": [{"id": "f41", "bead_ids": ["px-e1.1"], "state": "accepted", "rounds": 2,
            "commit_task_id": "t310", "commit_state": "done"},
           {"id": "f44", "bead_ids": ["px-e1.4"], "state": "running", "rounds": 1}],
 "next": {"ready": ["px-e1.2"], "needs_decision": ["px-d1"], "blocked_by_run": ["px-e1.5"],
          "failed": []},
 "scope_log": [{"at": "2026-11-28T10:02:11Z", "bead": "px-e1.7", "change": "added"}],
 "progress": {"done": 3, "total": 8}}
```

`default_moved` counts the commits on the default branch since the last update
of this branch, per repo. It helps lesson (a). Exit `0`, or `1` if the run is
unknown.

### 3.5 `singl feature wait`

```
singl --json feature wait --run fr2 [--timeout 3600] [--interval 5]
```

The command waits until the run's current flow has ended **and** its outcome
is written: the commit task has settled and the beads are marked. `flow wait`
cannot do this, because it exits `0` before the commit (prime.md:235-242).

| Exit | `outcome` |
|---|---|
| `0` | `idle` — no live flow, the last flow was accepted and its beads are marked. `run.state` tells what is next (`active`, `waiting`, `ready_to_land`). |
| `1` | `flow_failed` — the last flow ended `rejected`/`errored`/`cancelled`, or its commit task failed |
| `1` | `waiting_human` — returns early. A flow step asked a question. The JSON names the task and the question. |
| `1` | `timeout` — `timed_out: true` |

### 3.6 `singl feature land`

```
singl --json feature land --run fr2 [--dry-run] [--keep-workflow] [--no-check]
```

`--no-check` is refused unless `land.allow_skip_check` is set in the project.
The steps, for each repo with commits on the branch (repos with no commits are
skipped):

1. **Lock.** One land at a time per project (in the daemon, held in memory and
   in the run record). A second land waits for the lock or fails with
   `CONFLICT` if `--no-wait` is given.
2. **Preconditions.** The run is `ready_to_land`, or `land_failed` for a retry.
   No live agent in the workflow. Every worktree is clean (`diff workdir`). No
   open decision bead in scope.
3. **Update.** If there is an origin, fetch it. Then merge the land base
   (§5.1 `land.base`, default: the local default branch) into the feature
   branch, in its worktree. A conflict aborts the merge (`git merge --abort`),
   lists the files, and ends with `land_failed`. Resolution: §6b.
4. **Pre-land hooks** (§6c), in each repo worktree, with the env of §5.3.
5. **Check.** The project's `check` command runs once in the workflow dir, on
   the updated tree. The tree is the default branch plus this feature. A
   non-zero exit gives `land_failed`, with the last 100 lines of output.
6. **Merge.** The feature is merged into the default branch with
   `land.merge_style` (`merge` = `--no-ff` merge commit, the default;
   `squash`; `ff`). Step 3 already contains the default branch, so this merge
   has no conflicts. The daemon checks that the default branch did not move
   since step 3 (compare and swap on the ref). If it moved, it goes back to
   step 3. Where the default branch is checked out (the main checkout), that
   checkout must be clean, and the daemon runs the merge there. If it is not
   checked out, the daemon builds the commit in a temporary detached worktree
   and moves the ref with `git update-ref <ref> <new> <old>`.
7. **Push**, only if `land.push: true`. Never otherwise.
8. **Close beads** in dependency order (needed beads first, the target last):
   `bd close` as `singularity`, with reason
   `landed in main at <merge sha> (feature run fr2; bead commits api@1a2b3c4)`.
   Remove the label. Set `singl.state=landed`.
9. **After-land command**, if configured (§5.1). It is not run on a dry run.
10. **Cleanup.** `workflows remove` (`internal/service/local/project.go:418`).
    It deletes the worktrees and the local and remote feature branches. This
    is skipped with `--keep-workflow`, or when any repo did not merge.

`--dry-run` runs the fetch and the preconditions. It computes each repo's
merge with `git merge-tree --write-tree` (no worktree change, git ≥ 2.38; the
host has 2.56.1). It lists the hooks and the check that would run, the merge
style, and the close order. It changes nothing. With `--check` it also runs
the hooks and the check on a temporary detached worktree.

```json
{"run": "fr2", "dry_run": false, "outcome": "landed",
 "repos": {
   "api": {"base_ref": "main", "update": "merged", "update_commit": "5be0f11",
           "hooks": [{"name": "migration-order", "exit": 0}],
           "merge": {"style": "merge", "commit": "c0ffee1", "default_before": "9f1c2e0"},
           "pushed": false},
   "web": {"base_ref": "main", "update": "up_to_date",
           "merge": {"style": "merge", "commit": "d15ea5e", "default_before": "44ab01d"},
           "pushed": false}},
 "check": {"command": "make check", "exit": 0, "duration_secs": 212},
 "closed": ["px-c9", "px-e1.1", "px-e1.2", "px-e1.3", "px-e1.4", "px-e1.6", "px-e1.5", "px-e1"],
 "workflow_removed": true}
```

`outcome` is `landed`, `would_land` (dry run), `refused` (precondition),
`conflict`, `hook_failed`, `check_failed`, `merge_failed` or `partial` (some
repos merged and some not; the per-repo fields say which). Exit `0` only for
`landed` and `would_land`, `1` for the others, `2` for usage.

Mode "merge when green" (decision 7) is `land.auto: true` in the project
config, or `--auto-land` on `feature start`. Then the sweep starts the same
land when the run reaches `ready_to_land`. A failed auto-land stops at
`land_failed` and does not retry.

### 3.7 `singl feature abandon`

```
singl --json feature abandon --run fr2 [--remove-workflow]
```

- It cancels the live flow of the run, if there is one (`flow cancel`).
- Not-started beads get their prior status and assignee back, from the run
  record.
- `done_on_branch` and `failed` beads go back to their prior status. Each gets
  a comment: "work for this bead exists on branch `feat/x` (commits …) and was
  not landed; feature run fr2 was abandoned". `singl.state=abandoned`. The
  work is not lost, and the note says where it is.
- The branch and the worktrees are kept by default. The JSON gives the
  `workflows remove` command. `--remove-workflow` runs it. That deletes the
  branch, so the CLI asks for confirmation on a TTY.
- Run state → `abandoned`, the runtime slot is freed, and `runtime.teardown`
  runs.

### 3.8 `singl feature list`

```
singl --json feature list [--project proj-px] [--state active,ready_to_land]
# → {"runs": [{"id": "fr2", "project": "proj-px", "target": "px-e1", "state": "active",
#              "branch": "feat/px-e1-export-reports", "progress": {"done": 3, "total": 8},
#              "live_flow": "f44"}]}
```

### 3.9 Errors

| Case | Code | Exit |
|---|---|---|
| Unknown run or bead | `NOT_FOUND` | 1 |
| A second flow in the same run, bead not ready, target held, branch exists, no free slot, land lock held with `--no-wait` | `CONFLICT` | 1 |
| A workdir outside the workflow, an empty `--beads`, `--no-check` not allowed | `BAD_REQUEST` | 1 |
| Missing required flag, `--json` with a streaming verb | — | 2 |
| bd not ready or bd fails | `BEADS_NOT_INSTALLED` / `BEADS_NOT_INITIALIZED` / `BEADS_FAILED` (`internal/api/errors.go:26-28`) | 1 |

## 4. Existing pieces: reuse and change

| Piece | Today | With feature runs |
|---|---|---|
| `workflows create` | Refuses an existing branch (`workflow_branch.go:50`). Cuts from a freshly fetched `origin/<default>` (`workflow.go:503-518`). | Reused by `feature start`. **Change:** an option `--base local` cuts from the local default branch when it is ahead of origin. The land step merges into the local default branch. If the branch is cut from a stale origin ref, it starts from old code. This branch is an example: it was cut from `origin/master`, which does not have the beads code that local `master` has. |
| `workflows remove` | Deletes the worktrees and the local and remote branches (`project.go:418`) | Used by land cleanup. Abandon keeps the workflow by default. |
| `flow start --bead` | Refuses a bead with an open `blocks` dependency (`internal/service/local/beads_work.go:55-60`). Claims it (`beads_work.go:88`). | **Change:** `flow start` or `queue add` with a `--workdir` inside a run's workflow is refused (`CONFLICT`: "use `singl feature flow --run fr2`"). Outside runs, nothing changes. `feature flow` uses its own readiness rule: a needed bead counts as done when it is `done_on_branch` in **this** run. |
| Bead lifecycle (`internal/beadsync/lifecycle.go`) | Closes the bead with the commit hash when the flow is accepted and the commit task is done (`lifecycle.go:270-275`). Comments on any other end (`:231-239`). | **Change:** a flow with a `run_id` gets a third outcome, "mark on branch". It does not close. It sets the label and metadata for each `met` bead, writes the commit for each repo (from `WorkDirCommits`, `internal/beadsync/commits.go:150`), and comments. `not_attempted` beads get a comment. The "no new commit" and signature-once rules stay the same. Closing moves to land. |
| `queue add --bead` | Claims the bead and closes it when the task is done (`bead_start.go:65`) | Refused inside a run's workflow (as above). No other change. |
| Beads resolution | Per project: root `.beads`, else per repo; a worktree means its main repo (`resolve.go:152`) | Unchanged. The run fixes `beads_dir` at start. |
| Self-committing flow steps | Recorded as `committed_head` (`internal/flow/rounds.go:293`). Reviewers review from `base_head`. | Unchanged. The bead's `commits` is the range from the flow's `base_head` to the head after the commit task, for each repo. |
| Agent env and paragraph | `BEADS_DIR` and the beads paragraph go to queued agents (`internal/service/local/beads_agent.go:26`) | Extended: the runtime env of §5.3 goes the same way (as `pinBeads`, `beads_agent.go:80`). The paragraph adds "you work in feature run fr2; file follow-ups with `bd create --deps discovered-from:<bead>`; do not close beads". |
| Questions | A step that asks waits as `waiting_human` (prime.md "Questions") | Unchanged. `feature wait` returns early for it. The orchestrator answers only from the beads, house rules and decisions. Anything else goes to the owner. |
| Flow continue | Continues `rejected`/`errored`/`cancelled` (`internal/flow/continue.go`) | Unchanged. In a run, it moves the beads `failed → in_flow`. |
| TUI Beads view | Issue list per project (`internal/app/views/beads.go`) | §8 |

## 5. Project configuration

### 5.1 Where it lives

A new optional block `feature_runs` on the project in `projects.json`, next
to `context_files` (`internal/project/config.go:18-28`):

```json
"px": {
  "name": "px",
  "repos": [ ... ],
  "feature_runs": {
    "branch_template": "feat/{target}-{slug}",
    "check": "make check",
    "check_timeout_secs": 1800,
    "land": {
      "base": "local",
      "merge_style": "merge",
      "push": false,
      "auto": false,
      "allow_skip_check": false,
      "after_land": "",
      "hooks": [
        {"name": "migration-order", "run": "scripts/check-migration-order.sh", "repos": ["api"]},
        {"name": "ordered-dirs", "builtin": "ordered_prefix", "dirs": ["api/db/migrations"]}
      ]
    },
    "flow_defaults": {"max_rounds": 3, "timeout_secs": 1800, "effort": "medium",
                      "review_prompt": "Check the tests run against the real database."},
    "house_rules": "Run `make test` before you finish. Never edit generated files under gen/.",
    "house_rules_file": "docs/HOUSE-RULES.md",
    "merge_rules": "CHANGELOG.md: keep both entries, newest first. gen/: never merge by hand, run `make gen`. config/*.yaml: union of keys; on a value conflict ask.",
    "runtime": {
      "slots": 3,
      "env": {"COMPOSE_PROJECT_NAME": "px-{slot}", "API_PORT": "{port}",
              "DATABASE_URL": "postgres://localhost:5432/px_{slot}"},
      "port_base": 18100, "port_step": 10,
      "setup": "scripts/runtime-up.sh", "teardown": "scripts/runtime-down.sh",
      "exclusive": ["check"]
    }
  }
}
```

### 5.2 Precedence

- Settings (check, land, flow defaults): `feature start`/`feature flow`/`feature
  land` flags, then the run record (fixed at start), then `projects.json`, then
  the built-in defaults. A run copies the config at start. So a config edit
  applies to new runs only, and `feature status` shows the values in use.
  Exception: `check` and `hooks` are read again at land time, because the
  project may have fixed its check meanwhile.
- House rules: the texts are joined, not replaced, in this order: project
  `house_rules`, the file `house_rules_file` (read from the **main checkout**,
  not from the branch, so a flow cannot change its own rules), run `--rules-file`,
  flow `--prompt`. The prompt says that a later section wins on a conflict.
  Every implement, fix and review prompt of a run's flows contains this text.

### 5.3 Runtime resources (lesson e)

`slots` limits the number of active runs per project. `feature start` takes
the lowest free slot and stores it on the run. `{slot}`, `{port}` (=
`port_base + slot*port_step`), `{run}` and `{branch_slug}` are filled in the
`env` values. The env goes to every agent of the run's flows, and to `setup`,
`teardown`, hooks, `check` and `after_land`. `exclusive: ["check"]` makes
checks run one at a time per project, for a resource that cannot be shared
(one test database, one GPU). Without a `runtime` block, nothing is set and
runs are not limited.

## 6. Hard-won lessons, answered

**(a) Branches that pass alone can fail together. Where does the check run?**
At land, on the merged tree: the default branch plus this feature (§3.6
steps 3-5). Landing is serialized per project. So the second run to land
merges a default branch that already has the first run, and its check tests
the combination. The merge in step 6 checks with compare-and-swap that the
default branch did not move after the check. If it moved, the update and the
check run again. Flows do not run the full check: they run what the house
rules say. `feature status` shows `default_moved`. The orchestrator can run
an early update flow (below) when the default branch moved a lot.

**(b) Merges collide on shared files. Who resolves, with which rules?**
An agent, in a flow, never the orchestrator and never the daemon. When step 3
of a land finds a conflict, the land stops at `land_failed` with the file
list. The orchestrator then starts
`singl feature flow --run fr2 --update` (no `--beads`). This is an *update
flow*. Its goal is built by the daemon: "merge `<land base>` into this branch;
resolve conflicts with these rules: `<merge_rules>`; keep both sides'
intent; for generated files run the generator, never merge them by hand". The
reviewer reviews the merge result. The commit step commits the merge. Then
`feature land` again. The same update flow can run any time before landing,
to take conflicts early.

**(c) Migration numbers collide or land out of order.**
A generic **pre-land hook** step (§3.6 step 4). It runs after the update, on
the merged tree, so it sees both sides' migrations. It gets
`SINGL_BASE_COMMIT`, `SINGL_MERGE_BASE`, `SINGL_FEATURE_BRANCH` and
`SINGL_ADDED_FILES` (a file that lists the paths added on the branch since the
merge base). Two forms:
- `run`: a project script. A non-zero exit stops the land with its output.
- `builtin: "ordered_prefix"` with `dirs`: the daemon checks that each file
  that this branch added in those directories has a numeric prefix that is
  unique and greater than every prefix that is already on the base. It works
  for `0042_x.sql`, `20261127_x.go` and similar names.

In v1 the hooks only **detect**. The fix (renumbering) is done by an update
flow, whose goal quotes the hook output. We do not let a hook change and commit
files during land, because then the daemon commits code nobody reviewed.
(Open question 5.)

**(d) Some beads need an owner decision.**
In the graph, such a bead is a bd `decision`-type bead (a type that bd
supports, A.12). The bead that needs the decision depends on it with `blocks`.
The graph shows it as `needs_decision` and lists it under "Decisions open".
The run never claims a decision bead and never starts a flow on one
(`feature flow` refuses it). Its dependents stay `waiting`. When nothing
else can run, the run goes to `waiting`. The owner decides by closing the
decision bead with the decision in the reason (`singl beads close --project …
--id px-d1 --reason "semicolon, UTF-8 with BOM"`). `GoalFromBead` already
lists dependencies (`bead_goal.go:54-72`). It will also add the close reason of
each closed decision bead, so the implementer reads the decision. If an agent
finds an undecided matter during a flow, it asks (`ask_questions`). The
orchestrator passes the question to the owner, or files a decision bead and
cancels the flow. It never guesses.

**(e) Worktrees share runtime resources.** §5.3: slots, templated env,
`setup`/`teardown`, and `exclusive` checks.

**(f) Large screenshots broke the event stream.** Fixed in `2604193`
("Read agent streams with no limit on line length"). Nothing to design here.

## 7. The orchestrator's method

### 7.1 Text for prime.md (new step "2d — feature runs")

> **2d — a feature, as one run.** To build a feature from beads, take one
> target bead (usually an epic). Its feature run holds everything below it, on
> one branch, and lands once.
>
> 1. **Read the graph first.** `singl --json beads graph --project P --id T`.
>    Check `overlaps` (beads another run holds), `needs_decision` and
>    `warnings`. Overlaps: work around them, or ask the owner to make the shared
>    bead its own small feature and land it first. Open decisions: ask the owner
>    **now**, before you start. Do not decide for them.
> 2. **Start the run.** `singl --json feature start --project P --target T`.
> 3. **Split the graph into flows.** You decide this, not the daemon.
>    - Group small beads that touch the same files or the same concept, and
>      whose acceptance criteria one reviewer can check in one pass (about 2-4
>      beads, under ~400 changed lines together).
>    - Give a bead its **own flow** when it is big, risky, or hard to review:
>      database migrations, dependency or lockfile upgrades, security or
>      permission logic, public API changes, wide refactors.
>    - Never group beads from different layers unless the later bead needs
>      only the earlier bead, and both are small.
>    - Never group a migration with the code that uses it.
> 4. **Order.** Lower layers first. Within a layer, the riskiest first (fail
>    early), then the ones that unblock the most beads.
> 5. **Run one flow at a time.** `singl --json feature flow --run R --beads a,b`
>    then `singl --json feature wait --run R --timeout 7200`. Exit `0`: read
>    `feature status`, choose the next flow. A bead back at `ready`
>    (`not_attempted`) goes into the next flow.
> 6. **A rejected or errored flow:** read `flow show`. Then use `flow continue
>    --id F [--rounds N]` when the findings converge. Never start a new flow for
>    the same beads, never fix by hand, never commit. If the goal itself was
>    wrong (a bead's text is wrong), fix the bead text with `beads update`,
>    then `flow cancel`, then a new `feature flow`.
> 7. **Review findings.** For each finding of an accepted flow (minor ones
>    included), decide:
>    - It must be fixed before the feature ships → `beads create … --deps
>      discovered-from:<bead>` and `beads dep add --id <target> --on <new>`.
>      The new bead joins the graph at the next sweep.
>    - Otherwise → `beads create … --deps discovered-from:<bead>`, outside the
>      graph.
> 8. **Land** when `feature status` says `ready_to_land`. First run
>    `feature land --run R --dry-run`, then `feature land --run R`. On `conflict`
>    or `hook_failed`: run `feature flow --run R --update`, then land again. On
>    `check_failed`: run a fix flow for the beads the failure points to, or an
>    update flow, then land again.
> 9. **Stopped** (a bead failed and nothing else can run): report to the owner
>    the failed bead, its flow, the last findings and the branch. Do not
>    abandon on your own.
>
> Never: run two flows in one run at the same time; `flow start` or `queue add`
> in a run's worktree; work on a bead outside the graph in a run; implement a
> `needs_decision` bead or guess a decision; close, reopen or reassign a run's
> beads with `beads close/update`; resolve merge conflicts yourself; push or
> deploy unless the project config says so; `feature abandon` without the
> owner's approval.

### 7.2 One line for skill-singularity/SKILL.md

> - Build a feature from beads as one feature run: `beads graph` first, then
>   `feature start`, one `feature flow` at a time (you choose the split), and
>   `feature land`. Never hand-fix, never guess a decision, never touch a bead
>   outside the graph.

### 7.3 Worked example

Graph (from §3.1): epic `px-e1` "Export reports" with children `.1` migration,
`.2` repository layer, `.3` CSV writer, `.4` API endpoint, `.5` permission
check, `.6` docs and config flag. Outside the epic: `px-c9` (csv library
upgrade, needed by `.3`), `px-d1` (decision: delimiter and encoding, needed by
`.3`). `.5` also needs `px-a4`, which run `fr1` (`feat/roles`) holds.

1. `beads graph` shows: overlap `px-a4` (fr1), decision `px-d1`. The
   orchestrator asks the owner about `px-d1` now, and notes that `.5` waits for
   fr1.
2. `feature start --target px-e1` → `fr2`. It claims 8 beads. `px-d1` and
   `px-a4` are not claimed.
3. Plan (the orchestrator's own plan, not stored by the daemon):

   | # | Flow | Beads | Why |
   |---|---|---|---|
   | 1 | f41 | `.1` | A migration gets its own flow |
   | 2 | f42 | `.2` | Medium size, needs `.1` |
   | 3 | f43 | `px-c9` | A lockfile change has a wide effect, so its own flow |
   | 4 | f44 | `.3` | After `px-d1` is closed by the owner |
   | 5 | f45 | `.4` | Core endpoint, the biggest review |
   | 6 | f46 | `.6` (+ `.5` if fr1 has landed) | Small; same area |

4. f41 accepted in round 2. `feature wait` → `0`, `.1` is `done_on_branch`
   (`api@1a2b3c4`). f42 accepted. f43 rejected at the round cap (a test is
   flaky after the upgrade). The orchestrator runs `flow continue --id f43
   --rounds 2` and the flow is accepted in round 5.
5. The owner closes `px-d1` ("semicolon, UTF-8 with BOM"). `.3` is `ready`.
   f44 is accepted.
6. f45 (`.4`) is accepted with two minor findings: "export loads all rows in
   memory" and "no rate limit". The orchestrator decides: rows in memory is
   blocking for real data sizes, so it creates `px-e1.7` with
   `discovered-from:px-e1.4` and `beads dep add --id px-e1 --on px-e1.7`. At the
   next sweep `px-e1.7` joins the scope (`scope_log: added`) and is claimed. The
   rate limit is not blocking, so `px-k2` is created outside the graph.
7. fr1 has not landed. `.5` is still `blocked_by_run`. f46 runs `.6` and
   `.7` together (both small, in the same handler). The reviewer reports `.6
   met`, `.7 not_met`, so the verdict is read as a reject, and round 2 fixes
   `.7`. The flow is accepted.
8. The run is `waiting` (only `.5` remains, held by fr1). The orchestrator
   reports this to the owner. fr1 lands, so `px-a4` closes and `.5` becomes
   `ready`. f47 runs `.5`. The epic is now `done_on_branch` and the run is
   `ready_to_land`.
9. `feature land --dry-run`: `api` merges with no conflict, but `web`
   conflicts in `CHANGELOG.md` (fr1 also added an entry). The orchestrator runs
   `feature flow --run fr2 --update`. An agent resolves it with the
   `merge_rules` and the reviewer accepts. `feature land`: the `ordered-dirs`
   hook finds `0043_reports.sql` while main now has `0043_roles.sql` from fr1,
   so the outcome is `hook_failed`. A second update flow renames the migration
   to `0044`. `feature land` → check green → merged → 9 beads closed in order
   → workflow removed.

If f43 had stayed rejected and the owner had said "stop": `.3`, `.4`, `.5`,
`.6` and `.7` cannot be reached. `.2` was already done. The run goes
`stopped`. The branch keeps `.1` and `.2`, and the orchestrator reports.

## 8. TUI

The Beads view (`F9` repo mode, `F10` project mode, `g i`) gets a **Runs**
section above the issue list, for the selected project:

- one row per run: id, target, branch, state, progress `5/8`, the live flow;
- on `enter`: the run's graph as layers, with state icons (the same data as
  `feature status`), the scope-log entries, and the last land result;
- `a` jumps to the live flow in the Flows view. `r` refreshes;
- in the issue list, a bead of a run shows `fr2·on-branch` / `fr2·in-flow`.

Left to the CLI and the orchestrator, on purpose: starting a run, choosing the
split, starting flows, landing, abandoning. These are decisions or actions
that cannot be undone. The TUI shows the next command (`ready to land: singl
feature land --run fr2`) but does not run it.

## 9. Build order

| # | Milestone | Needs | Tests | User-visible result |
|---|---|---|---|---|
| M1 | `beads graph`: closure (§2.2), layers, states from bd, overlaps from `singl.run` metadata, cycle error | — | Closure and layering on fixture graphs (epic, a child target, an outside dependency, a dependent that must stay out, a cycle, a decision); a CLI harness with fake bd (`internal/beads/beadstest/fake.go`) | An orchestrator can see and split a graph today, by hand, with plain `flow start --bead` |
| M2 | Run record and store; `feature start/status/list/abandon`; claims and release; live-scope sweep; `flow start`/`queue add` refused in a run's worktree | M1 | Store round-trip and restart; claim rollback on failure; scope add and remove; abandon restores the prior status | Runs exist and own their beads. Overlaps are real. |
| M3 | `feature flow` (multi-bead goal, readiness rule, one live flow per run); verdict `beads` field and its rules; lifecycle "mark on branch"; `feature wait` | M2 | Verdict table of §3.3 case by case; the lifecycle marks once across restart; partial flow; `flow continue` in a run | A whole feature can be built on one branch |
| M4 | `feature land` in stop mode: dry run, update, check, merge styles, CAS on the default ref, close in order, cleanup; land lock; `--update` flows; `feature_runs` config (check, branch template, merge style, house rules, merge rules) | M3 | Temp git repos: conflict, check failure, default moved during land, a repo with no commits, squash/merge/ff, the default branch checked out or not | One-command landing |
| M5 | Pre-land hooks (`run`, `ordered_prefix`); runtime slots and env; setup/teardown; `exclusive` check; `land.auto`; `land.push` | M4 | Hook env and failure; slot allocation and release; env reaches agents and the check | Parallel runs that do not share ports or DBs; merge when green |
| M6 | TUI Runs section | M2 (rows), M3 (flows) | View tests as in `internal/app/views/beads_test.go` | Runs are visible in the TUI |

Each milestone updates prime.md and the help text (`cmd/singl/cmd_help.go`) for
its own commands. The prime.md text of §7.1 goes in with M3, and the land
steps with M4.

## 10. Open questions for the owner

1. **Claim all beads at `feature start`, or each bead at its flow start?**
   Recommendation: at start (§2.7). Ownership is clear early, and overlaps show
   before work begins. The cost: beads show `in_progress` before anyone works
   on them. The `singl.state=queued` metadata says so.
2. **Land into the local default branch or into `origin/<default>`?**
   Recommendation: local, with `land.push: false` by default, and a run branch
   cut from the local default (`workflows create --base local`). Today a
   workflow is cut from `origin/<default>`, and that can miss local commits (as
   this branch does).
3. **Default merge style.** Recommendation: `merge` (a real `--no-ff` merge
   commit, so one feature is one merge to revert). `squash` and `ff` as options.
4. **Partial acceptance.** Is "accept with a `not_attempted` bead" allowed
   (§3.3)? Recommendation: yes. `not_met` and missing beads are always read as
   reject.
5. **May pre-land hooks change files** (for example, renumber migrations) and
   have the daemon commit the result? Recommendation: not in v1. Hooks only
   detect, and an update flow fixes and gets a review.
6. **Config in `projects.json` only, or also a file in the repo** (for
   example `.singularity/feature-runs.json`, versioned with the code)?
   Recommendation: `projects.json` only in v1. `house_rules_file` already lets
   the rules text live in the repo.
7. **Refuse plain `flow start`/`queue add` inside a run's worktree?**
   Recommendation: yes. Without that, rule 4 (one flow at a time) cannot be
   enforced.
8. **Decision marking:** only `decision`-type beads, or also a label such as
   `needs-decision` on the bead itself? Recommendation: decision beads only.
   They give the owner one place to write the decision, and bd already blocks
   dependents on them.
9. **Auto-claim beads that join the scope mid-run** (§2.3)? Recommendation:
   yes, and `status` shows them as `added since start`.

## 11. Out of scope

- A daemon-started, autonomous orchestrator. The commands above are the tools
  such an agent would use later. Nothing here assumes a person or a Claude
  session at the other end, but nothing here starts one.
- Working on beads outside a target's graph inside a run.
- Parallel flows in one worktree, or two flows of one run at the same time.
- Deploying. A deploy can only be the owner's `after_land` command.

## Appendix A — bd 1.3.4 behaviour, tested

These were run in `/tmp/bdplan/repo` (a new git repo, `bd init --non-interactive
--prefix ft`, `HOME` set to a temp dir). Graph: epic `ft-njj` with children
`.1`–`.4`. `.2` needs `.1`, `.3` needs `.2` and `.4`, `.4` needs `ft-86g`
(outside the epic). `ft-59s` (outside) needs `.2`.

**A.1 Version.** `bd --version` → `bd version 1.3.4 (7ef2fd05e)`.

**A.2 `bd show <epic> --json` does not list children.** It gives only
`"dependent_count": 4, "dependency_count": 0`. Children come from
`bd dep list ft-njj --direction up --json`, each with
`"dependency_type": "parent-child"`.

**A.3 A child lists its parent as a dependency.**
`bd list --all --json --limit 0` gives, for `ft-njj.3`:
`[{"issue_id":"ft-njj.3","depends_on_id":"ft-njj.4","type":"blocks"},
{"issue_id":"ft-njj.3","depends_on_id":"ft-njj.2","type":"blocks"},
{"issue_id":"ft-njj.3","depends_on_id":"ft-njj","type":"parent-child"}]`.
One call gives every edge.

**A.4 `bd graph` is the connected component, not the scope.**
`bd graph ft-njj --json` → `layout.Layers`:
`[["ft-86g","ft-njj","ft-njj.1"],["ft-njj.2","ft-njj.4"],["ft-59s","ft-njj.3"]]`.
`ft-59s`, which *depends on* the epic's work, is included. The epic itself is
in layer 0.

**A.5 `bd dep tree` goes up through parents and not down into an epic.**
`bd dep tree ft-njj` → only `ft-njj: Epic: export reports [P2] (open) [READY]`.
`bd dep tree ft-njj.3` → includes `ft-njj: Epic ... [parent-child]`.

**A.6 `in_progress` keeps dependents blocked.** With `BD_ACTOR=singularity bd
update ft-njj.1 --claim`, `bd ready --json` → `['ft-njj', 'ft-86g']`
(`.2` is not ready). `bd close ft-njj.2` → `cannot close blocked issue:
ft-njj.2 is blocked by [ft-njj.1] (use --force to override)`, exit 1. Note: an
epic with open children is still listed by `bd ready`.

**A.7 A custom status does not unblock, even with category `done`.**
`bd config set status.custom "on_branch:wip"`, then
`bd update ft-njj.1 --status on_branch` → `.2` is not ready, and its close is
refused. With `on_branch:done`: `bd ready` → `['ft-njj', 'ft-86g']`, the close
is refused in the same way, and `ft-njj.1` disappears from the default
`bd list`. `bd statuses --json` lists the built-in statuses and their
categories.

**A.8 Labels and metadata on an `in_progress` bead, and queries.**
`bd update ft-njj.1 --status in_progress --add-label singl:on-branch
--set-metadata singl.run=fr3 --set-metadata singl.branch=feat/export-reports
--set-metadata singl.commit=abc123` → exit 0.
`bd list --has-metadata-key singl.run --json` →
`[('ft-njj.1', 'in_progress', ['singl:on-branch'], {'singl.run': 'fr3', ...})]`.
`bd list --metadata-field singl.run=fr3 --status in_progress --json` →
`['ft-njj.1']`.

**A.9 bd protects a claimed bead from other actors.** As `BD_ACTOR=owner`:
`bd close ft-njj.1` → `cannot close ft-njj.1: assignee is "singularity", actor
is "owner"; reclaim or use --force to override` (exit 1).
`bd update ft-njj.1 --assignee owner` → `cannot reassign ft-njj.1: held by
"singularity" (in_progress) ...` (exit 1). Adding a label is allowed (exit 0).
`bd update --if-status open ...` on an `in_progress` bead → exit 13, nothing
written.

**A.10 The beads database is not in git.** `.beads/.gitignore` lists `dolt/`,
`embeddeddolt/`, `*.lock` and other files. The storage is Dolt.

**A.11 `--claim` takes a 5-minute lease.** After `bd update ft-86g --claim`:
`bd show ft-86g --long` → `Lease: expires in 4 mins (heartbeat just now)`.
`bd reclaim --help`: "reverts in_progress issues whose lease has gone stale
back to ready", with a default grace of `--older-than 10m`. A status and
assignee set with plain `bd update` has no lease. That is the reason why
singularity's `Claim` does not use `--claim` (`internal/beads/commands.go:189-196`).

**A.12 Decision beads.** `bd q "Decide: CSV delimiter and encoding" -t
decision` → `ft-3q1`, `issue_type: decision`. `bd dep add ft-njj.4 ft-3q1`
blocks `.4`. bd also has `bd gate create --type=human --blocks <id>`. We do not
use it: the owner closes a gate with `bd gate resolve`, and a gate has no
place for the decision text.

**A.13 Dependency types** (`bd dep add --help`): `blocks|tracks|related|
parent-child|discovered-from|until|caused-by|validates|relates-to|supersedes`.
The default is `blocks`, "which excludes the dependent from bd ready".
`bd create --waits-for` adds a `waits-for` edge.

## Implementation notes

Added during implementation. The sections above are as approved. Where they
differ from this section, this section says what the code does.

### M1: `singl beads graph`

Code: `internal/beads/graph.go` (scope, cycle), `graph_state.go` (states,
layers, warnings), `graph_holds.go` (what `bd ready` holds against a `ready`
bead), `internal/service/local/beads_graph.go`,
`cmd/singl/cmd_beads_graph.go`. bd behaviour below is from bd 1.3.4.

**Where the plan and real bd, or the plan and itself, differ**

1. **The §3.1 example omits `px-a4`.** By §2.2 it is in scope, and §3.2 and
   §7.3 treat it so. The graph lists it. The same graph therefore has 10 beads,
   four in L0, and counts `ready 2, waiting 5, needs_decision 1,
   blocked_by_run 2`. (The example's counts add up to 8, not 9.)
2. **`blocked_by_run` has two forms**, to match both §2.4 and the example. A
   bead that a run holds has `held_by {"run"}`. A bead that *directly* needs
   such a bead has `held_by {"run","bead"}`. It does not spread further: the
   next bead up is `waiting`. With several held needs, `held_by` names the
   first by ID.
3. **`bd list --all --json --limit 0` is not every issue** (against §2.2 and
   A.3). It hides gates, so a `bd gate create --blocks` blocker would be a
   dangling edge. The daemon adds `--include-gates --include-infra
   --include-templates --include-ephemeral`.
4. **Cycles are real.** bd refuses a `blocks` cycle, but accepts a loop closed
   by `waits-for`, and one through a parent (epic → child → X → epic).
   `bd dep cycles` reports neither. The error code is `CONFLICT` (§3.9 names
   none), exit `1`. As §2.2 says, any cycle in the scope is an error, also one
   with a closed bead in it. The daemon walks from the target and names the
   first cycle that it finds.
5. **A block on a parent passes down in bd.** `bd ready` leaves out all
   descendants of a parent that has an open `blocks` or `conditional-blocks`
   dependency, or a `waits-for` whose gate is closed (note 18). Nothing passes
   through a closed parent. §2.2 does not follow child → parent, so the graph
   can call such a child `ready`. The states follow the plan; the warning
   `parent_blocked` says so. `flow start --bead` accepts such a child today.
6. **parent-child is followed down from a parent of any type**, not only an
   epic. bd refuses to close any parent with open children.

**States and overlaps without a run record**

7. The states are `closed`, `needs_decision` (any decision bead that is not
   closed, whoever has it), `blocked_by_run`, `held`, `waiting` and `ready`.
   They are tested in this order: closed, decision, the bead's own holder, a
   held need, an unfinished need.
8. **`held` includes the actor `singularity`.** An `in_progress` bead of
   `singularity` with no live `singl.run` is a plain `flow start --bead` or
   `queue add --bead`, running or ended without a close. §2.4 has no row for
   it, and `ready` would invite a second flow on it. `in_progress` with no
   assignee is not held.
9. **There are no "active runs" to compare with** (§3.1). A run holds a bead
   when the bead is `in_progress`, its assignee is `singularity` or empty, it
   has `singl.run`, and `singl.state` is not `abandoned` or `landed`. An
   overlap's `branch` and `state` are `singl.branch` and `singl.state` as
   written. The example shows `in_flow`, but §2.7 only defines `queued` as a
   written value; M2 and M3 must decide what they write. `run` is always null.
10. `counts` covers the whole scope. It has `held` only when it is not 0.

**What the plan left open**

11. **`--depth N`** (named, not defined): show only beads at most N edges from
    the target; `0`, the default, shows all. It cuts the view only. States,
    layer numbers, counts, overlaps and the cycle check use the whole scope.
    The warning `depth_limit` says how many it hid.
12. **Hidden beads** (closed without `--all-states`, or too deep) are also left
    out of `needs`, `needed_by`, `edges` and `layers`, so the answer has no
    dangling IDs. Layers count unfinished needs only. A closed bead is in L0.
    A layer with nothing shown stays as an empty array, so that `layer` stays
    its index; empty layers at the end are dropped. A hidden target leaves
    the tree's header without a title.
13. **Warning codes.** Besides `decision_open`: `external_dependency` and
    `missing_dependency` (an ID that is not in this workspace, another repo's
    workspace included; not followed, and it does not make a bead wait),
    `depth_limit`, and these on a `ready` bead: `parent_blocked` (note 5),
    `waits_for_gate` (note 18), `deferred_until` (note 19), `status_not_open`
    (`deferred`, `blocked`, a custom status, or `in_progress` with no
    assignee) and `gate_open` (the bead is a bd gate; only decision beads are
    `needs_decision`, open question 8).
14. **cwd.** §3 says the commands "never resolve from the cwd, the same rule
    the beads verbs have". The beads verbs do have a cwd fallback for humans,
    with a warning when stdout is not a terminal (prime.md). `graph` does the
    same as they do. prime.md tells orchestrators to always pass `--project`.
15. **JSON.** `via` is `child` when any scope bead has the bead as a child,
    even if a dependency edge also reaches it. A bare repository adds `repo`
    next to an empty `project`, as other beads answers do. `beads` is ordered
    by layer, then ID; IDs compare their dotted parts as numbers (`.2` before
    `.10`).
16. **The tree** is printed as it is, also on a terminal, because a markdown
    renderer would break its columns. Needs are in ID order. `children` stands
    for the unfinished children that nobody holds. `(outside the epic)` marks
    a `via: dependency` bead of an epic target that has no other state note;
    the children of an outside epic are not marked.
17. Issue listings and `beads show --json` now carry bd's `metadata`.

**Where bd 1.3.4 decides "ready" differently**

18. **`waits-for` does not wait for the bead it names** (against §2.2 and
    §2.4, which read "Y is needed"). In bd, X `waits-for` Y is a gate on Y's
    direct *children*, whatever the status of Y. The default gate,
    `all-children`, is closed while a child is not closed. `any-children`
    (in the edge's `metadata`, a string of JSON) is closed while there are
    children and none is closed. With no children the gate is open. A closed
    gate blocks X and, as in note 5, all its descendants. M1 keeps the plan's
    reading for states, layers and cycles: X is `waiting` until Y is closed.
    The results:
    - `bd ready` can offer a bead that the graph calls `waiting` (Y is open,
      with no children or with all of them closed).
    - A loop closed by `waits-for`, which the graph refuses (note 4), is not
      always a deadlock in bd: with no children behind the edge, bd offers
      the waiter.
    - The other direction would be unsafe, so it has a warning. When Y is
      closed and a child of Y is not, X can be `ready` in the graph while bd
      holds it: `waits_for_gate`. For a parent of X it is `parent_blocked`.
    prime.md tells the orchestrator. M3's readiness rule for `feature flow`
    must choose between the two readings again.
19. **`defer_until` hides work too** (the plan does not name it). While it is
    in the future, `bd ready` leaves out the bead, also when its status is
    `open` again, and its direct children, also when that parent is closed.
    It does not reach grandchildren. The warning is `deferred_until`.
20. **The warnings are a copy of bd's rules, not all of `bd ready`.** bd also
    leaves out some of its own kinds of record (seen: wisps, and the types
    `message`, `molecule` and `gate`). Only `gate` has a warning. A test
    against real bd (`cmd/singl/cmd_beads_graph_ready_test.go`, about one
    minute, skipped with `-short` or without bd) checks that a `ready` bead
    has a hold warning exactly when `bd ready` does not offer it, for the
    blocking, gate, status and defer cases of notes 5, 13, 18 and 19. Run it
    after a bd upgrade. M2 and M3 must not treat the graph's `ready` as bd's.
21. **`flow start --bead` checks less than the graph.** It refuses a closed
    bead, a bead with its own open `blocks` or `conditional-blocks`
    dependency, and bd refuses a claim when another actor holds the bead.
    Nothing else is checked.

### M2: run record, `feature start/status/list/abandon`, claims, live scope

Code: `internal/featurerun` (record, store, registry, the pure view),
`internal/beads/claim.go` (what may be claimed; guarded claim and release),
`internal/service/local/feature*.go`, `project_run_workflow.go`,
`internal/project/workflow_base.go`, `internal/daemon/featureruns.go`,
`cmd/singl/cmd_feature*.go`. Numbers go on from M1.

**Claims**

22. **A run claims only `open` beads.** §2.7 says "every open, unheld bead".
    A bead that is `deferred`, `blocked`, `pinned`, `hooked`, in a custom
    status, or `in_progress` with no assignee is not claimed
    (`why: "status deferred"`). The sweep claims it when it is `open`. An open
    bead with an assignee is claimed, and a release gives the assignee back.
23. **bd records are not claimed** (this answers note 20): the types `gate`,
    `molecule`, `message`, `agent`, `role`, `rig` and `merge-request` (the
    last four are custom types, and `bd ready` leaves them out too), wisps
    (`ephemeral`) and templates. The graph has a new warning for them,
    `not_work`; a gate keeps `gate_open`.
24. **Claim and release are compare-and-swap** (`bd update --if-status
    --if-assignee`, exit 13). All runs and all `--bead` work act as
    `singularity`, so A.9 does not keep them apart. A lost claim at start is
    `CONFLICT`. The daemon also has one lock per beads database.
25. **`prior` is stored before bd is asked, and stays when the claim fails**,
    because bd may have written. A release writes only while bd shows the
    bead `in_progress`, held by `singularity` or nobody, with this
    `singl.run`. Other beads are listed in `left`.
26. A release of a bead with no work removes `singl.run`, `singl.branch` and
    `singl.state`. At abandon, a `done_on_branch` or `failed` bead keeps the
    first two, gets `singl.state=abandoned`, loses the label
    `singl:on-branch`, and gets the comment of §3.7. `singl.state` now has the
    values `queued` and `abandoned` (note 9).

**States**

27. **`ready` means that the run holds the bead.** A bead with nothing to wait
    for that the run does not hold (note 22 or 23, or a failed claim) is
    `waiting`, with the new warning `not_claimed`, which gives the reason. The
    same warning is on an unheld `waiting` or `blocked_by_run` bead. An ended
    run shows the plain graph states plus the stored ones.
28. **An epic target's `done_on_branch` is derived**, not stored (§2.4 lists
    it as a stored state) and not written to bd. So a bead that joins takes it
    back with no extra rule. A sub-epic in the scope has no such rule.
29. Run state: a `closed` target gives `ready_to_land`, as a
    `done_on_branch` one does. `waiting` also covers beads that the run cannot
    claim. In M2, no flow stores a state, so `stopped` and the stored states
    are tested through the record only.
30. `progress.total` counts the beads that the run claimed or has a state for.
    `done` are those of them that are closed or finished on the branch. This
    gives the 8 of the §3.4 example at start. `counts` has `in_flow`,
    `done_on_branch`, `failed` and `landed` only when they are not 0.
31. **Live scope.** Only a bead with no stored state is released when it
    leaves. `in_flow` and `failed` beads stay in the run. A `done_on_branch`
    one gets the note `carried`, a `removed` log entry, and is listed in
    `beads` after the others, with no layer. If it comes back, that is
    `added`. A release that fails keeps the bead in the run; the next sweep
    tries again.
32. **A cycle, or a target that is gone, sets `run.scope_error`.** `status`
    then exits `0` with empty `beads`, `layers` and `next`. Nothing is claimed
    or released, and the run state does not change. `abandon` still works.
33. `feature status` does the sweep for its run, so it can write to bd, and
    its route is a POST. `feature list` runs no bd; it shows the records.

**Start and abandon**

34. **`--base local` always cuts from the local default branch** (§4 says
    "when it is ahead of origin"; open question 2 says local). When local is
    behind origin, a warning with code `base` says so. A repo with no local
    default branch is `CONFLICT`, and no worktree is made. `workflows create`
    has the flag too (`origin` is the default). The workflow stores it, so a
    repo that `project update` adds starts the same way.
35. **More refusals than §3.2** (`CONFLICT`): a target that another actor
    holds, that note 22 or 23 excludes, or that is a decision; and a target
    that has a live run.
36. The default branch is the built-in `feat/{target}-{slug}`, with the slug
    cut at 40 characters. `feature_runs` config is M4; runtime slots, env and
    setup are M5, so `slot` is null and the record has no `land` field yet.
37. **The undo of a failed start never touches a remote**: the branch was not
    pushed, and an unreachable origin must not stop the undo. A run's workflow
    is all repos or none. `git worktree add -b` creates the branch before it
    refuses a path, so `ensureWorktree` now removes that orphan (for
    `workflows create` too).
38. **When an undo or an abandon cannot release a bead, the run stays**, with
    `releasing` and `release_error`. The sweep then claims nothing for it.
    `feature abandon` (again) finishes. A comment that fails is only a warning
    that holds the comment's text.
39. `abandon` answers `run`, `released`, `left`, `workflow_removed`,
    `remove_command`, `workflow_error` and `warnings`. With
    `--remove-workflow` the CLI asks before anything happens; "no" changes
    nothing. The daemon removes the workflow only if it is in the run's
    directory. If the removal fails, the run is abandoned and the exit is `1`.

**Targets, JSON and plain work**

40. Feature verbs take a target from the flags `--project` and `--repo` only:
    no cwd, `SINGL_REPO` or `.singl.json` (against note 14, as §3 says).
    `start` needs one. For `status` and `abandon` it is optional (the §3.4 and
    §3.7 examples have none), and a wrong project is `BAD_REQUEST`.
    `resolved_from` is `flag`. For `list` with no filter, it and `project` are
    empty. `beads_dir`, with a filter or without, is set when every listed run
    has the same one, and is empty otherwise (also for an empty list).
    (Corrected in M3, see note 68: M2 said that `beads_dir` is always empty
    without a filter.)
41. JSON beyond the examples: `run` of `status` also has `project`,
    `workflow_dir`, `base`, `scope_error` and `release_error`. Its beads are
    graph beads plus `flow`, `commits`, `added_by` and `note`. `flows` is `[]`
    until M3, and `live_flow` is `""`. The record also has `repos`,
    `scope_error`, `releasing`, `release_error`, `progress`, `created_at` and
    `ended_at`, and per bead `note` and `claim_error`.
42. `beads graph` sets `run` when a live run has that target. Its states stay
    those of bd, so the run's own beads are `blocked_by_run` there.
43. **`--bead` is also refused for a bead that a live run holds, in any work
    dir** (`CONFLICT`). §4 says that nothing changes outside runs, but this
    bead is in a run: both claim as `singularity`, so bd would let the plain
    flow take the bead and close it.
44. The refusal text of open question 7 says that `feature flow` is not in
    this version yet. M3 removes that.
45. **Not guarded in M2:** `flow continue`, `flow retry-step` and `queue
    retry` of old work whose directory is now a run's; `agents spawn`;
    `workflows remove` of a run's branch. A `--bead` start that races a
    `feature start` on the same bead is not locked out either.
46. If `<state-dir>/runs` cannot be used, the feature verbs answer
    `UNAVAILABLE`: a run kept in memory only would leave claims in bd after a
    restart. If the daemon dies during a start, the record is there, and the
    sweep finishes the claims.

### M3: `feature flow`, bead verdicts, mark on branch, `feature wait`

Code: `internal/featurerun/readiness.go`, `internal/beads/graph_readings.go`,
`internal/flow/verdict_beads.go`, `run_goal.go`, `internal/beadsync/run.go`,
`internal/service/local/feature_flow.go`, `feature_flows.go`,
`feature_settle.go`, `feature_progress.go`, `feature_retry.go`,
`cmd/singl/cmd_feature_flow.go`, `cmd_feature_wait.go`. Numbers go on from M2.

**Open points for the owner**

47. **OPEN: how to read `waits-for` (note 18).** Not decided. `feature flow`
    takes a bead only when both readings allow it: the plan's (§3.3: every
    needed bead is done or in `--beads`) and bd's (nothing that makes
    `bd ready` leave it out). Beads in one `--beads` set count as done for one
    another in both readings, and so do beads that are `done_on_branch`. When
    the two disagree, the refusal says "the two readings of X disagree" and
    which side holds what. The rule is the one function `flowReadiness`
    (`internal/featurerun/readiness.go`). A choice changes that function: for
    the plan's reading, drop bd's holds that come from a waits-for gate (the
    codes `waits_for_gate`, and `parent_blocked` when the parent's hold is a
    gate); for bd's reading, drop the plan's `waits-for` edges. Two limits:
    the graph's states, layers, cycle check and the run state still read
    `waits-for` as the plan does (M1), so bd's reading also needs a change
    there, because a run with no `ready` bead is `waiting` and takes no flow.
    And with "both", a bead that only one reading allows can be done only
    together with the bead in dispute, or after the edge is fixed.
    The same function names every other disagreement: whenever one side holds
    something that the other does not, the refusal gives each side's own
    holds, so that none shows up only at the next try. One such case is not
    about `waits-for`: for a sub-epic with an open child the plan waits on the
    parent-child edge, and bd has no hold.
48. **OPEN: a blocker on the epic target holds all children.** "Both readings"
    also covers bd's other rules (`parent_blocked`, `deferred_until`). §7.1
    step 7 (and §7.3 step 7) add a finding as a blocker of the target. bd then
    leaves **every** child of that epic out of `bd ready` (tested with real bd;
    note 5). So `feature flow` refuses the other children until the new bead is
    `done_on_branch` or is in the same `--beads`. §7.3 still works, because it
    puts `.7` into the flow with `.6`. prime.md tells the orchestrator. (bd
    itself refuses a block of an epic on its own descendant.) If the owner
    wants only the plan's rule for these, it is the same function.
49. **OPEN: leftovers of a failed flow.** The work of a rejected flow stays
    uncommitted in the tree, and so does accepted work whose commit step
    failed. §3.3 does not say what a later flow does with it, and its commit
    step commits whatever is there. M3 does not refuse such a flow, because
    §7.1 step 6 (fix the bead text, cancel, new flow) needs it. The answer has
    a warning. The goal has a section "Uncommitted changes from earlier work"
    that tells the agents, the reviewer included: which earlier flows marked
    nothing, with their beads and how they ended; to keep or fix what belongs
    to the beads of this flow; and not to remove, revert or rewrite another
    bead's work without asking. Any uncommitted or untracked file counts. The
    daemon cannot tell which file is whose.
    **Accepted work whose commit step failed:** its beads are `failed`. The
    cheap way out is `queue retry` of the commit step, which is possible only
    until another flow of the run starts or goes on (note 62). `feature flow`
    for other beads then warns that the retry is lost. A later flow's commit
    step may commit that work with its own; the beads stay `failed`, because a
    commit of another flow never counts (note 59). A flow that takes them is
    marked only when it makes a new commit. So it works while the work is
    uncommitted. If another flow committed the work already, such a flow makes
    no new commit, and only the owner can settle the beads (for example `beads
    close --force`). prime.md therefore says to retry at once, and else to give
    those beads the next flow. The owner may want more: refuse a flow that does
    not take them while the tree is dirty.
50. **A sub-epic is a normal bead** (note 28). When its children did all its
    work, a flow on it makes no commit, so it ends `failed` (note 60). Only
    the epic *target* is done by derivation.

**`feature flow`**

51. **A `failed` bead may go into a new flow.** §3.3 does not list it. A
    `stopped` run's fix flow and §7.1 step 6 need it. The older flow can then
    not be continued (note 62).
52. Checks, in this order: the run has not ended, is not landing and is not
    being abandoned; no other flow of the run is at work; the scope can be
    computed; every ID exists (`NOT_FOUND`); every bead passes (one `CONFLICT`
    names all that do not; a bead outside the scope is `CONFLICT` too); the run
    is `active`, `stopped` or `land_failed`; the work dir is in the workflow
    (`BAD_REQUEST`). The run state comes after the beads, because the bead
    message says more. The epic target is refused by name. A bead named twice
    counts once. No `--beads` flag is a usage error (exit `2`); an empty one is
    `BAD_REQUEST`.
53. **One live flow** is more than "not terminal". An accepted flow is live
    until its commit step has ended: the commit agent works in the same tree.
    A flow that has ended but whose end is not written yet (note 58) also keeps
    the next one out. `flow remove` is refused until then. A flow that the run
    record lacks (the daemon died between the two saves) is adopted by its
    `run_id`.
54. **Goal.** `GoalFromBead` now adds "Decided: <close reason>" under a closed
    `decision` dependency (§6d), for plain `--bead` work too; only direct
    dependencies have it. "Not in this flow" leaves out the target, decisions,
    bd records, and closed and done beads. House rules are the run's
    `--rules-file` only; the project's rules are M4. Hashes have 12 characters.
    The flow has no `bead_id`; its title is "fr1: a, b" unless `--title` is
    given.
55. The goal says "stop and ask", and every work prompt said that no user
    answers and not to wait. For a run flow, the implement and fix prompts now
    allow that one kind of question. Agents of run flows also get the paragraph
    of §4 ("you work in feature run fr1 …").

**Verdict**

56. The table is as in §3.3. Further cases, all against the work: an unknown
    `result` is `not_met`; one bead with two different results is `not_met`; a
    `beads` value that is not a list of objects counts as no list; entries for
    other beads are dropped. With "all `not_attempted`" there is one finding
    for each bead. An `accept` with a blocker or major finding is a reject as
    before, with no extra findings. Flows outside a run read no `beads`.
57. The commit step's prompt has the whole goal, also after a partial accept,
    so its commit message can name a bead that was not attempted.

**Mark on branch**

58. The lifecycle finds each end of a run flow and keeps the "once per
    signature" rule. The signature is the flow state and end time or, for an
    accept, the commit task with its state and end time. The feature service
    writes the end under the run's lock (`SettleRunFlow`), because the sweep
    changes the same record. A write is safe to repeat: the bd updates set the
    same values; a comment is skipped when the bead has that exact text; the
    record is saved after each bead; and it keeps the signature of the written
    end (`flow_results`). Tests cover a restart before the write, after it, a
    lost mark on the flow, and a bd that writes a comment and then fails. (So
    two ends with the very same comment text give one comment.)
59. `singl.state` now has `queued`, `in_flow`, `done_on_branch`, `failed` and
    `abandoned` (this answers note 9). The `in_flow` write is best effort; the
    record counts. `singl.commits` and the record have full hashes
    (`api@<40>,web@<40>`); comments have 12 characters. A commit is the newest
    one per repo of the **run** that is the flow's own work, up to the end of
    its commit step, whatever `--workdir` was. **No commit of another flow
    counts.** While no other flow works, the count starts at the flow's start,
    so a retried commit step and a continued flow keep what they committed
    before. When another flow has worked since, `flow continue` and `flow
    retry-step` first store a new point (the time and each worktree's HEAD,
    `work_bases`), and only later commits count. The run keeps `last_flow`, the
    flow that started or went on last, to know this. The price: work that the
    flow committed before the other flow does not count any more, so a
    continued flow that adds no commit ends `failed`. That is the safe side of
    "no new commit".
60. **No new commit** (the lifecycle's "held" rule): the `met` beads are
    `failed`, with a comment, and `feature wait` says `flow_failed`. A
    `not_attempted` bead is `ready` again, also when the commit step fails. A
    retried commit step is written again; after beads are marked, a later
    retry changes nothing, however it ends. An end of a flow that is not
    `last_flow` any more (its queue was removed, say) marks nothing and writes
    no bead; the record keeps the outcome and the reason it had. An end that
    changes no bead also keeps its time.
61. A bead that the run no longer holds when the end is written (someone
    closed or took it) gets no bd write. The record still gets the state; a
    closed bead shows as `closed`.

**`flow continue`**

62. "Unchanged" in §4 is not enough. `flow continue` and `flow retry-step` on
    a run flow are refused (`CONFLICT`) when the run takes no flow, another
    flow is at work, or one of the flow's beads is not its own any more (a
    later flow has it, it is done on the branch or ready again, or the run
    does not hold it). So `retry-step` cannot reopen a marked flow. The
    readiness rule is not checked again. Both verbs are also refused for a
    plain flow whose directory is now in a run's worktree, which closes a part
    of note 45. `queue retry` is guarded too, under the run's lock: of the
    tasks of a run flow it takes only the current commit step of an accepted
    flow that is `last_flow`, while the run takes a flow and no other one is
    live or unwritten. A retried work or review step would put an agent into
    the tree that no flow knows of; `retry-step` and `continue` are the way for
    those. A retry of any other task whose work dir is in a live run's workflow
    is refused. Still not guarded: `agents spawn`, `workflows remove`, and the
    `--bead` race. (Added in M4, note 87: `queue remove` of the queue of a
    run flow is refused, under the run's lock, while that flow is live or its
    end is not written; before, the end then read as "gone" and the beads
    were failed although their commit was on the branch.)

**`feature wait` and `abandon`**

63. `wait` polls a new route, `/api/feature/progress`. It runs no bd while
    there is something to wait for. With an outcome, it syncs the run once, so
    `run.state` and `next` are current. The flow that counts is the live one,
    else the one whose end is not written, else `last_flow` (also when its
    record is removed). The times at which ends were written do not count: an
    old end can be written again. A run with no flow is `idle`. For an ended
    run the outcome is `idle` if that flow was accepted, else `flow_failed`.
    `--timeout` has no limit by default, as in the other waits (the `3600` of
    §3.5 is read as an example). JSON: `outcome`, `run`, `flow`, `waiting`,
    `reason`, `next`, `timed_out`, `waited_secs`.
64. `abandon` also cancels the commit step of an accepted flow. A bead
    `in_flow` counts as having work: like `done_on_branch` and `failed` it
    keeps `singl.run`, `singl.branch` and `singl.commits`, with
    `singl.state=abandoned`, and gets the comment. The lifecycle writes
    nothing for an ended run.

**Other**

65. `feature flow --json` is the flow record plus `project`, `resolved_from`
    and `warnings`. `flows` of `status` has `settled`.
66. prime.md has §7.1 without the land step; the last step says that there is
    no `feature land`. It adds what notes 48, 49, 55 and 60 need. The line of
    §7.2 in SKILL.md leaves out `feature land` until M4.
67. For M4: an update flow is a run flow with no `bead_ids`. The verdict
    rules, the marks and the `continue` checks do nothing for an empty list,
    but its end would read as "no new commit" when there is nothing to commit.
    `feature flow` refuses an empty `--beads` today, and a `ready_to_land` run
    takes no flow, while §6b wants an update flow at any time before a land. **A commit that `feature land` makes (the merge of its update
    step) is not the work of a flow**, but note 59 only knows about flows.
    Land must count as other work: it must set `last_flow` to a value that is
    no flow ID, before it commits. Then a later `flow continue` counts only
    from that point, and no older commit step can be retried. Without this, a
    continued flow could be marked with the merge of a land. `feature wait`
    already skips a `last_flow` that names no flow (`lastFlow`,
    `feature_progress.go`); it then takes the last of `flows`.
68. **Two M2 review findings.** (a) Note 40 did not agree with the code about
    `feature list` with no filter; the note is corrected in place. (b) A
    release erased `singl.*` metadata that a bead had before the claim, such
    as the note of an abandoned run. `prior` now has it (`prior.metadata`,
    with `singl.commits`), a release gives it back, and a claim removes an
    older `singl.commits`. A claim made again by the same run keeps what the
    first one saved. Records from M2 have no `prior.metadata` and release as
    before.

### M4: `feature land` (stop mode), update flows, `feature_runs`

Code: `internal/project/feature_config.go` (the config),
`internal/featurerun/land.go` (the land record and its wire types),
`internal/git/land.go` (merge-tree, commit-tree, compare-and-swap, the
fast-forward of a checkout), `internal/service/local/feature_land.go` (lock,
preconditions, dry run), `feature_land_steps.go` (update, check, merge),
`feature_land_close.go` (close, cleanup, restart), `feature_update.go`
(update flows, house rules), `internal/flow/update_goal.go`,
`cmd/singl/cmd_feature_land.go`. Numbers go on from M3. Git is 2.56.1, bd
1.3.4.

**Where M4 differs from section 3.6**

69. **A default branch that moved during the land stops it** (outcome
    `default_moved`), as the M4 task says; it does not go back to step 3. A
    new `feature land` updates and checks again. Every landing repo is
    verified (default branch and checked tip) before the first ref moves
    (note 91), so a move during the check merges nothing; `partial` is left
    for a repo whose merge fails after another repo moved, or a land after an
    earlier partial one.
70. **The merge commit is built without a worktree.** After the update the
    default branch is an ancestor of the run's branch, so the merge has the
    branch's tree: `merge` is `git commit-tree <branch>^{tree} -p <default>
    -p <branch>` (what `git merge --no-ff` makes), `squash` the same with one
    parent, `ff` is the branch's tip. No temporary detached worktree. git
    runs no hook for `commit-tree`; the update merge in the run's worktree is
    a plain `git merge`, with the repo's merge hooks.
71. **Where the default branch is checked out** (in any worktree of the repo,
    from `git worktree list`, not only the main checkout), the land checks
    that HEAD is still the tip the update saw, that no tracked file has a
    change and that no merge, rebase, cherry-pick, revert or bisect is in
    progress, and then runs `git merge --ff-only <new commit>` there: ref,
    index and files move together (with `--no-overwrite-ignore`). An
    untracked or ignored file is allowed, but git refuses to overwrite one
    (`merge_failed`, nothing moved, the file stays). Without that flag `git
    merge` overwrites an ignored file that the merge brings in, such as a
    local `.env` that the branch force-added (seen in review, round 2).
    A change to a tracked file there is a precondition refusal, checked before
    the land starts and again at the merge. Where the default branch is not
    checked out, only the ref moves: `git update-ref <ref> <new> <old>`. A
    commit made in that checkout between the check and the fast-forward makes
    the fast-forward fail (seen); a reset to an older commit in that moment is
    not seen.
72. **Conflicts are found before anything changes.** The update first
    computes each repo's merge with `git merge-tree --write-tree`; a conflict
    in any repo stops the land with nothing changed in any repo (section 3.6
    merges and then aborts). The merge in the worktree merges the commit that
    was inspected (`default_at_update`), and the compare-and-swap is against
    that commit. A merge that still fails is aborted.
73. **Outcomes beyond section 3.6:** `default_moved` (note 69),
    `branch_moved` (note 90),
    `close_failed` (everything merged, bd refused a close) and `interrupted`
    (the daemon stopped before anything was merged). `hook_failed` is M5. A
    refused land is an answer (`outcome: refused`, exit `1`), not an error,
    and changes nothing, not even the land record. The answer's `run` is the
    run ID, as in the section 3.6 example, with `state` beside it.
74. **More preconditions:** every bead of the scope is closed, done on the
    branch or landed (a stored `done_on_branch` target stays done when a bead
    joins, so the target alone is not enough); each worktree has the run's
    branch checked out with no operation in progress; each repo has its local
    default branch; no agent of the engine works in the workflow (any agent,
    not only the run's flows).
75. **Fetch:** where a repo has an origin, the land fetches
    `origin/<default>` (one minute at most) and warns when that fails or when
    the local default branch is behind it. It lands into the local branch all
    the same and pushes nothing (open question 2).
76. **Check:** `sh -c <check>` in the workflow dir, with the daemon's
    environment, in a process group of its own that is killed at
    `check_timeout_secs` (default 1800). The last 100 lines are kept on a
    failure. With no `check` configured there is no check step, and a
    warning. **Not done: `--dry-run --check`** (hooks and check in a temporary
    worktree); a dry run names the check it would run.
77. **Repos with no commits** on the run's branch (the branch is in the
    default branch) are `update: no_commits` and skipped. A run with no
    commits in any repo lands with no merge and closes its beads.
78. **The land lock** is a channel of one per project handle, in memory. A
    waiting land gives up when its caller goes; once it has the lock, a land
    goes on whether or not the caller waits. The CLI's request has no
    backstop timeout (the check may take longer than the client's ten
    minutes); an interrupt stops only the waiting. "In the run record" is the
    state `landing` with the land record (note 82).
79. **Close:** the beads done on the branch and the target (an epic target
    by derivation, also when it was closed meanwhile), needed beads first:
    `blocks`, `conditional-blocks` and `waits-for` from the bead to what it
    needs, and children before their parent (bd 1.3.4 refuses to close a
    bead with an open blocker and a parent with open children); ties by ID,
    the target last. bd's close has no label flag, so the land closes first
    and then writes `singl.state=landed` and removes `singl:on-branch` with a
    guarded update on the closed bead (bd 1.3.4 allows that; a second close
    exits `0` and keeps the first reason). A failed mark is a warning. A bead
    that the run no longer holds and that is not closed is left, with a
    warning. The reason names each merged repo when the project has several:
    `landed in api main at <sha>, web main at <sha> (feature run fr1; bead
    commits api@<sha>)`.
80. **Cleanup** is `workflows remove` (section 3.6, step 10), which also
    deletes the branch on origin when it is there; the run's branch is
    normally never pushed. A failed removal leaves the run `landed` with
    `workflow_error`; the CLI warns on stderr and exits `0`.
81. **After `partial` or `close_failed`**, a new land keeps what is merged: a
    merged repo is copied from the last land record and neither updated nor
    merged again; a land whose repos are all merged goes on with the close.
    While part of the run is merged (in any state until it is landed), it
    takes no bead flow and no abandon, which would give the beads back
    although their work is merged; it takes an update flow while some repo
    is left to merge (note 92). Abandon is also refused while a land runs.
    The close and the cleanup only go on when the workflow holds no work
    made after the merge (note 94).
82. **A daemon that stops in the middle of a land:** the record is saved
    before each step that changes git or bd (the commit a merge will move the
    default branch to is saved before the ref moves). The sweep finds a run
    that is `landing` and that this daemon does not land, takes the project's
    land lock, and reads git: an update merge that was cut off is aborted (or
    kept, when its commit was made); a default branch that has the recorded
    commit (is at it, or went on after it) counts as merged. When everything is merged, the daemon finishes
    the close and the cleanup itself (resume). Otherwise the run is
    `land_failed`: `partial` when a repo is merged, else `interrupted`, with
    nothing merged (a clean stop). `feature land` does the same when it finds
    such a run.
83. **Before the update commits, `last_flow` becomes `land`** (note 67).

**Update flows and the config**

84. **`feature flow --update`** starts a run flow with no `bead_ids` (not
    with `--beads`). It is allowed while the run is `active`, `waiting`,
    `stopped`, `ready_to_land` or `land_failed`, also with part of it merged
    while some repo is left (note 92). Its goal (`UpdateGoal`) tells the agent to run `git merge
    --no-ff --no-commit <default>` in each worktree that lacks the default
    branch, to resolve the conflicts by `merge_rules` (generators for
    generated files), not to commit, and to make the check pass; it quotes
    the last land's failure (files, the end of the check's output), and has
    the house rules and `--prompt`. The reviewer has no `beads` field to
    fill. The commit step commits the merge. Its end is `marked` when the
    commit step made a new commit, else `failed` ("no new commit"), so
    `feature wait` says `idle` or `flow_failed`. It sets a `land_failed` run
    `active`, and the sync then gives the graph's state (`ready_to_land` when
    the target is done). **§7.1 step 8's "fix flow for the beads the
    failure points to" is not possible**: a done bead takes no flow (M3).
    prime.md says: an update flow, or a new bead that blocks the target,
    with a flow of its own. prime.md now has the land as step 8 of 2d, and
    SKILL.md the `feature land` of section 7.2 (note 66).
85. **`feature_runs`** is a key of the project in `projects.json` only
    (open question 6). It is read when it is used (the loader sees an edit),
    and checked then: a wrong `land.merge_style`, a `land.base` other than
    `local`, an unknown placeholder in `branch_template` or a negative
    timeout is `BAD_REQUEST`. A run copies `merge_style` at its start (the
    record's `settings`, shown in `status`); a run from before M4 has none
    and lands with the project's style at land time. `check`,
    `check_timeout_secs`, `allow_skip_check`, the house rules and the merge
    rules are read when used. `branch_template` knows `{target}` and
    `{slug}`; an empty slug takes the separator before it away. The keys of
    M5 (`land.push`, `land.auto`, `land.hooks`) and `land.after_land`,
    `runtime` and `flow_defaults` are kept when projects.json is rewritten,
    but not acted on; a land warns when one is set. `after_land` is in
    neither milestone's list, so it waits for M5.
86. **House rules** (note 54 left them to M4): the project's
    `house_rules`, then `house_rules_file`, then the run's `--rules-file`,
    then `--prompt`, in the goal of every bead flow and update flow (every
    prompt of a flow carries its goal). A relative `house_rules_file` is read
    from the main checkouts, at the place that the workflow dir stands for:
    a worktree's place in the workflow dir is taken off its repo's main path
    (for repos `x/api` and `x/web`, the directory `x`; `api/docs/RULES.md` is
    then the main checkout of api). A file that is missing or over 256 KiB
    is left out, with a warning on `feature flow`.

**The two M3 review findings**

87. (b) `queue remove` (note 62, corrected in place).
88. (a) Every call of the stateful fake bd runs the test binary again, and a
    binary built with `-race` sleeps one second at exit. `NewStateful` now
    sets `GORACE=atexit_sleep_ms=0` for those runs. Two flow tests took 70.9 s
    under `-race` before and 18.1 s after. With M4's tests, `go test -race
    ./cmd/singl/` takes 506 s on this host with the real-bd tests (they run
    bd itself, so this does not speed them up), and 365 s with `-short`. A fake
    bd call still costs about 180 ms under `-race`: the race runtime alone
    starts in about 12 ms, the rest is the package init of the large test
    binary. A small separate fake bd binary, built once per test run, would
    remove most of it; it is not done (it needs `go build` from a test and a
    place for the binary that is removed after the run). Instead the CI job
    runs `go test -race -timeout 30m` (review, round 2). In review round 3
    the small binary was built after all (note 93).

**Review, round 2**

90. **The merge lands the commit the check ran on, or nothing.** Before the
    check (also with no check), the land records each landing repo's branch
    tip as `checked`; the merge refuses a branch that is somewhere else
    (outcome `branch_moved`, nothing merged; `partial` when another repo is
    merged already). A commit made in the worktree during the check (by a
    person, a stray process or the check itself) would else land unchecked,
    with no bead for it. A new land updates, checks and merges what the
    branch has then.

**Review, round 3**

91. **Every repo is verified before the first ref moves.** The merge step
    first checks, for each landing repo that is not merged, that its default
    branch is still at `default_at_update` and the run's branch at `checked`
    (and contains the default branch); only then does it build and move the
    refs one by one, each with its own compare-and-swap. A default branch
    that moves during the check (the long step) now stops the land with
    nothing merged (`default_moved`), not `partial`. A move in the
    milliseconds between the verification and the last ref, or a merge that
    git refuses in a later repo (an ignored file in its checkout), can still
    leave a land `partial`.
92. **A partial land can be fixed.** Before, a run with a repo merged took
    no flow at all, so a conflict or a failed check in a repo left to merge
    (the remaining default branch got a conflicting commit) looped: the
    reason said "run an update flow", which was refused, and a new land gave
    the same conflict. Now:
    - `feature flow --update` (and `flow continue`, `flow retry-step` and
      the commit-step retry of an update flow) is allowed while some repo is
      left to merge. Its goal lists the merged repos as "merged by an
      earlier land of this run. Change nothing in this worktree"; the
      others as before. When every repo is merged, no flow runs (only the
      close is left).
    - A bead flow and abandon stay refused while part of the run is merged,
      in every state up to `landed` (before: only in `land_failed`; an
      update flow moves the run to `ready_to_land`).
    - A land (and the dry run) refuses when the run's branch in a merged
      repo is not at the commit that was merged (`merge.feature`): a land
      merges a repo once, so those commits would be lost. The reason names
      the commits (`git log`) and how to take them off (`git reset --keep`).
    - The reasons of `conflict` and `check_failed` say which repos an
      earlier land merged and that they stay merged.
    The manual way also works: the owner merges the default branch into the
    run's branch in the remaining worktree, commits, and lands again.
93. **The fake bd is a small binary** (`internal/beads/beadstest/fakebd`).
    `NewStateful` builds it once per test process with `go build`, without
    `-race`, into a temp dir that `beadstest.Main` (the TestMain of
    cmd/singl) removes after the tests. When it cannot be built, the test
    binary serves bd as before (with `GORACE=atexit_sleep_ms=0`). `go test
    -race -count=1 ./cmd/singl/` now takes 252 s on this host, real-bd tests
    included (was 491–506 s). The build costs about 12 s once per process
    when the build cache is cold for it.
94. **A cleanup removes no work made after the merge.** The cleanup
    force-removes the worktrees and the branch (`git worktree remove
    --force`, `branch -D`). A run can wait in `land_failed` (`close_failed`,
    or `interrupted` after everything was merged) for a long time, and a
    person can commit or edit in its worktrees meanwhile. Before, a land that
    went on with the close (note 81) checked only for a live flow and an
    abandon, and the dry run answered `would_land`. Now one guard
    (`cleanupRefusal`) gives the reason, or none:
    - the run's branch in a merged repo is not at `merge.feature` (note 92),
      or in a repo with nothing to land it has commits that its default
      branch has not;
    - unless the workflow is kept: a live agent in the workflow; a worktree
      with another branch (or a detached HEAD) or a git operation in
      progress; uncommitted changes, tracked or untracked (ignored files are
      not looked at, as for the precondition of a new land). A worktree that
      is gone has nothing left to lose and passes.
    A land that goes on with the close, and its dry run, refuse with that
    reason (`refused`, nothing closed). The `--keep-workflow` of this call
    decides, as it does for a new land (before, the flag of the earlier land
    was kept). The cleanup step itself runs the same guard before it removes
    anything, so a cleanup that the daemon does on its own after a restart
    (note 82), or the cleanup of a new land, keeps the workflow and puts the
    reason in `workflow_error` (the run is `landed`: the merge and the closes
    are done). A file that the check command leaves untracked in a worktree
    therefore keeps the workflow too, with that reason; the owner removes
    it with `singl workflows remove` when nothing in it is needed.

**For M5**

89. Pre-land hooks go between the update and the check (`landSteps` has the
    steps in a list; a `hook` phase and the outcome `hook_failed` fit there),
    with `SINGL_BASE_COMMIT` = `default_at_update` and the merge base from
    the record. `land.auto` can call the same land from the sweep when a run
    becomes `ready_to_land`, under the same lock. `land.push` goes after the
    merge, per repo, before the close; a land that stopped after a push must
    then be resumable like one after the merge. The runtime env must reach
    the check command (today: the daemon's environment). `exclusive` checks
    need a lock beside the land lock (the land lock already serializes the
    checks of one project's lands).


### M5: pre-land hooks, runtime slots and env, `land.auto`, `land.push`

Code: `internal/project/feature_config_runtime.go` (the `runtime` block and
the hooks of the config), `internal/featurerun/runtime.go` (the run's
runtime, `HoldsSlot`, `Env`), `internal/git/land_hooks.go`,
`internal/service/local/feature_runtime.go` (slots, setup, teardown,
exclusive, recovery), `feature_land_hooks.go`, `feature_land_auto.go` (push
and auto land), `internal/daemon/beads.go` (the env of agents). Numbers go
on from M4. Note 85's list of keys that are "not acted on" is now only
`land.after_land` and `flow_defaults`.

**Hooks (sections 3.6 step 4 and 6c)**

95. **A hook runs per repo, and `dirs` are relative to the repo's root.**
    The example of section 5.1 has `"dirs": ["api/db/migrations"]`, relative
    to the workflow dir. Here that is `"repos": ["api"], "dirs":
    ["db/migrations"]`. A hook runs in every repo that lands (not one with no
    commits, not one that an earlier land merged), or in those of `repos`; a
    repo name that the project lacks is `BAD_REQUEST`. A `run` hook is
    `sh -c` in the repo's worktree. Each hook is bounded by
    `check_timeout_secs`. Every hook runs, also after one failed, so that
    the update flow sees every problem; any failure is `hook_failed`, with
    nothing merged and the update merge kept on the branch, as after a
    failed check. `--no-check` does not skip the hooks. The update flow's
    goal quotes each failed hook's output. The hook script is read from the
    run's branch (the updated tree), not from the main checkout as
    `house_rules_file` is.
96. **The hook environment.** `SINGL_BASE_COMMIT` is the default branch that
    the update brought in (`default_at_update`). `SINGL_MERGE_BASE` is the
    merge base of the branch *before* the update with that commit (after the
    update it would always be `SINGL_BASE_COMMIT`). `SINGL_ADDED_FILES` lists
    what the branch adds compared with `SINGL_BASE_COMMIT`, not with the
    merge base: after the update, a diff from the merge base also lists the
    files that the default branch added. It is `git diff --no-renames
    --diff-filter=A`, so a renamed file counts as added. Also set:
    `SINGL_REPO`, `SINGL_DEFAULT_BRANCH`, `SINGL_FEATURE_BRANCH`,
    `SINGL_FEATURE_COMMIT` (the tip that is checked and merged), and the
    run's runtime env (note 101). The tip is recorded at the start of the
    hooks step now (before: of the check), so the merge refuses a commit
    made during the hooks too (`branch_moved`).
97. **`ordered_prefix`** looks at the entries directly in each directory
    (files and directories). An entry is new when the tip has it and
    `SINGL_BASE_COMMIT` has not. A name that does not start with a digit is
    not looked at (a README or `.gitkeep`). Numbers compare as numbers of
    any length (`0042` = `42`, `20261127` > `0043`). A new number must be
    above every number in that directory on the default branch. Two new
    entries may share a number only when their names agree up to the first
    dot (`0044_x.up.sql`, `0044_x.down.sql`). A directory that the default
    branch lacks takes any number. The output names the file, its number,
    and the highest entry on the default branch.
98. A dry run lists the hooks of each repo with `planned: true` and runs
    none (there is still no `--dry-run --check`, note 76).

**Runtime (section 5.3)**

99. **Slots count from 0**, as in the section 3.2 example (`fr2` has slot 1
    while `fr1` lives). The slot is chosen before the workflow is made, so a
    start with no free slot makes nothing and claims nothing (section 3.2
    puts the slot after the claims). **No table of slots exists: the run
    records decide.** A run holds its slot while it has not ended, and
    after the end until its teardown has ended. So a restart cannot leak a
    slot or give one twice. A per-project lock is held from the choice to
    the first save of the run. **A failed teardown frees the slot too**, with
    a warning: otherwise one broken script would hold a slot for ever, and
    only an edit of the record would free it.
100. **A run copies its runtime at the start**: the env with the
    placeholders filled in, `setup`, `teardown` and `exclusive`, so the
    teardown removes what the setup made, with the same env (section 5.2).
    An edit applies to new runs only. A run without the block (or from
    before M5) gets no slot and no env, not even the `SINGL_*` names.
    `{slot}` and `{port}` need `slots`, `{port}` needs `port_base`, and
    `port_step` defaults to 1. Unknown placeholders and bad names are
    `BAD_REQUEST`.
101. **The env** is the filled-in `env` plus `SINGL_RUN`, `SINGL_BRANCH`,
    `SINGL_WORKFLOW_DIR` and `SINGL_SLOT`. The daemon adds it, after
    `BEADS_DIR`, to every agent of a run flow (bead flows and update flows,
    all steps). The setup, the teardown, the hooks and the check get it on
    top of the daemon's environment. `feature status` shows it in
    `run.runtime.env`.
102. **Setup and teardown** run `sh -c` in the workflow dir, bounded by
    `check_timeout_secs`, with no lock held. **Nothing ever runs in a main
    checkout**: a workflow dir that is gone is recorded as an error, and
    nothing runs anywhere else. The setup runs after the claims and the
    first save, before `start` answers. If it fails, the teardown runs and
    then the start's undo, and the start is `CONFLICT` with the output.
    While the setup runs, the run exists and is `active`; a `feature flow`
    in that moment is not refused (refused since M6, note 129). Each command runs once: its start is
    saved before it runs. One that a stop cut off is ended by the next sweep
    with that error, and is not run again (a teardown runs again since the
    M6 review, note 133). The teardown runs in the land's
    cleanup step (before the workflow is removed, also with
    `--keep-workflow`), at an abandon (after the run is abandoned, before
    `--remove-workflow`), after a failed setup, and from the sweep for an
    ended run whose teardown never started (the daemon stopped in between).
    A failed teardown is a warning of the land or the abandon, not a failure.
103. **`exclusive` names steps, not only `check`.** Section 5.3 says that
    `exclusive: ["check"]` makes checks run one at a time per project. The
    land lock already does that, because only a land runs the check. So
    `exclusive` takes any of `setup`, `hooks`, `check` and `teardown`, and
    all the named steps of all runs of the project share one lock. For
    example, `["check", "setup"]` keeps a new run's setup from running
    during another run's check. `["check"]` alone gives nothing beyond the
    land lock today. A setup and a teardown use the run's copy of the list
    (note 100); the hooks and the check use `projects.json` at land time, as
    they read their commands then. A lock across projects (one host) is not
    done.

**`land.auto` and `land.push`**

104. **`land.auto`** is read from `projects.json` at each sweep, or comes
    from the run's `feature start --auto-land` (`settings.auto_land`).
    "Green" needs a check: without `check` nothing is landed by itself, and
    the log says why. The sweep lands each `ready_to_land` run, one after
    the other, at the end of the sweep and in the sweep (so a long check
    delays the next sweep). If the land lock is held, it tries at the next
    sweep. The land is the same as `feature land` (`land.auto: true` in the
    record). A refusal changes nothing, and the next sweep tries again. A
    land that fails leaves the run `land_failed`, and the daemon does not
    try it again. The run lands by itself again only when it is
    `ready_to_land` again (after an update flow).
105. **`land.push` is read at land time**, not copied at the start
    (section 5.2 copies land settings). So an owner who turns it off stops
    every push at once. A new phase `push` comes after the merge. It pushes
    each merge commit as `<commit>:refs/heads/<default>` to `origin`: never
    forced, two minutes at most, no prompt. A repo whose fetched
    `origin/<default>` has the commit already counts as pushed. A failure is
    `push_failed`: everything stays merged, nothing is closed, and the run is
    resumable (note 81). A new land pushes what is left and closes. With
    `push` turned off, it only closes. A restart after the merge goes on
    with the push phase. The cleanup's `workflows remove` still deletes the
    run's branch on origin when it is there (note 80).
106. **New outcomes:** `hook_failed` and `push_failed`. **New phases:**
    `hooks` (between update and check) and `push` (between merge and
    close). Per repo, the land record has `hooks`, `pushed`, `push_error` and
    `feature_at_update`. The run has `runtime`.

**The four M4 review findings**

107. (a) An error of a step that is not a finding of that step (bd or git
    could not run, a save failed) gets an outcome from its phase:
    `hook_failed` or `check_failed` before the merge, `merge_failed` in the
    update or the merge (`partial` when a repo is merged), `push_failed` in
    the push, and `close_failed` in the close and the cleanup. The run is
    `land_failed` as before, and a land goes on from there. (b) prime.md
    step 8 of 2d says what to do on `merge_failed` (and on `hook_failed` and
    `push_failed`). (c) `finishOrphan` reads the config first. When the
    config is not valid, the run stays `land_failed` and the reason says to
    fix `projects.json`. It does not stay `landing`. (d) "files moved in"
    is printed only for a merge that happened.

**Not done, and for M6**

108. `land.after_land` (section 3.6 step 9) is in neither the M4 nor the M5
    row of section 9. It is still not run, and a land warns. The same
    applies to `flow_defaults`.
109. For M6 (the TUI): `run.slot`, `run.runtime` (env, `setup_run`,
    `teardown_run`, each with exit and error), and per repo of `run.land`:
    `hooks` (name, kind, exit, output), `pushed` and `push_error`;
    `run.land.auto` says that the daemon started the land. `feature status`
    prints one "Runtime:" line, and the TUI can show the same.
110. Test time: with M5's tests, `go test -race -count=1 ./cmd/singl/`
    takes 295 s on this host, with the real-bd tests (default timeout: 600
    s).

**The M5 review findings (round 2)**

111. **A hook that changes a worktree fails** (open question 5 is now
    enforced, not only said). Before and after each `run` hook, the daemon
    reads `git status --porcelain --untracked-files=all` of every worktree
    of the run (ignored files are not looked at; nested worktrees are left
    out of their parent). Any difference fails the hook, also with exit 0:
    `changed` in its result lists the entries (at most 50), its output ends
    with them, and the land is `hook_failed` with nothing merged and no
    check run. The changes are left uncommitted: the daemon does not remove
    them, as it cannot tell what is whose. A new land then refuses (the
    worktrees have uncommitted changes, note 94's precondition), so the
    check never passes on files that the merge does not take; the update
    flow's agents see them (note 49) and commit what is right, under review.
    As a land starts only with clean worktrees, "before" is empty in
    practice, and a further edit of a file that was already changed would
    not be seen. `ordered_prefix` reads git objects only and is not
    watched. The check is not watched either: it may write build output,
    and the merge takes the checked commit (note 90).
112. **Output is bounded in bytes.** While a setup, teardown, hook or check
    runs, the daemon keeps only the last 64 KiB of its output. The record
    (and so the update flow's goal) keeps the last 100 lines and at most
    16 KiB of them, cut at a character, with `[cut] ...` in front when cut.
113. **An auto land starts only from `ready_to_land`**, checked again under
    the run's lock: a run that a manual land left `land_failed` after the
    sweep listed it is refused, not retried.
114. **Auto lands do not hold up the sweep** (changes note 104). The sweep
    starts, per project, one goroutine that lands that project's due runs
    one after the other; a project whose goroutine still runs is skipped
    until the next sweep. So a check of an hour (`check_timeout_secs`)
    delays neither the sweep of other runs nor the auto lands of other
    projects. A stop of the daemon does not wait for it: the land is left
    `landing` and the next start recovers it, as for a manual land.
115. **`runtime.env` refuses `BEADS_DIR` and every `SINGL_*` name**
    (`BAD_REQUEST`): the daemon sets them, and a project must not send the
    agents to another beads database or another run. Other names (`PATH`,
    `HOME`) are the owner's choice.

**The M5 review findings (round 3)**

116. **`feature start` and `feature abandon` wait as long as the daemon
    works** (as `land` does, note 78). They run the setup or the teardown
    inside the request, bounded by `check_timeout_secs` (default 30 min),
    while the CLI gave up after 10 min (`featureTimeout`, and the client's
    10-minute backstop). A long setup was then reported as a failure, while
    the daemon went on and made the run. Now the client sends both without
    the backstop (`postUnbounded`), and the CLI has no timeout of its own.
    An interrupt (Ctrl-C, SIGTERM) stops only the wait, and the daemon
    finishes. The other alternative (to bound setup and teardown below 10
    min) was not chosen: a `docker compose up --build` may need more, and
    `check_timeout_secs` is the owner's bound for every project command.
117. **No teardown while a setup runs** (this changes note 102). The start
    holds the setup's key (`<run>/setup` in the daemon's command map) from
    before the first save of the run until it answers. This includes the
    undo of a failed setup. While the key is held, `abandon` and `land`
    are refused (`CONFLICT`, "its setup runs now"). The sweep also does not
    take the setup for one that a stop cut off. Without this, a teardown
    could end before the setup, and the setup would leave what it made. A
    `feature flow` during the setup is still not refused (note 102; refused
    since M6, note 129).
118. **A setup that a stop cut off keeps the run from work** (this changes
    note 102). The sweep ends such a setup as failed ("stopped while it
    ran"). It does the same for a live run whose setup never started,
    because the stop came during the claims ("stopped before it ran").
    Neither is run again. From then on `feature flow` (bead and update
    flows) and `feature land` (also a land by itself) are refused with the
    reason and the command `singl feature abandon --run <id>`. The abandon
    runs the teardown. The run is not ended by itself: it may hold claims
    and work that the owner decides about. `feature status` already shows
    `setup FAILED`.
119. **The sweep does not wait for a teardown** (this changes note 102, in
    the spirit of note 114). A teardown that a stop left undone runs in a
    goroutine of its own, one per run. The command map keeps a second sweep
    from starting it again. A cut-off setup is still ended in the sweep,
    because that only writes the record. Tests wait for these goroutines,
    and for the auto lands, with `WaitAutoLands`.

**Example: a project like looz** (one repo, `looz`, whose check is `make
check` in a docker stack per worktree, whose main checkout is a live site,
and whose migrations in `internal/store/migrations` must be numbered after
the highest on `main`):

```json
"looz": {
  "name": "looz",
  "repos": [{"path": "/mnt/raid1/docker/looz", "name": "looz", "default_branch": "main"}],
  "feature_runs": {
    "check": "cd looz && make check",
    "check_timeout_secs": 3600,
    "merge_rules": "internal/store/migrations: never renumber a migration that main has; number this branch's new ones after the highest on main.",
    "land": {
      "merge_style": "merge",
      "push": false,
      "auto": false,
      "hooks": [
        {"name": "migration-order", "builtin": "ordered_prefix",
         "dirs": ["internal/store/migrations"], "repos": ["looz"]}
      ]
    },
    "runtime": {
      "slots": 2,
      "teardown": "cd looz && make clean",
      "exclusive": ["check", "teardown"]
    }
  }
}
```

The check, the hooks and the teardown run in the run's workflow dir or
worktree (`<workflow dir>/looz`), where the Makefile picks a compose
project for that worktree. Nothing runs in `/mnt/raid1/docker/looz`. Only
the land's fast-forward changes its files there (note 71), and only when
`main` is checked out there with no changes. `make clean` refuses the main
checkout by itself. `slots: 2` allows two runs, and so two stacks, at once.
`exclusive` keeps a teardown (which removes images) from running during a
check. No `env` is needed, because the Makefile already isolates ports and
databases per worktree. A project whose stack does not do that would set,
for example, `"env": {"COMPOSE_PROJECT_NAME": "looz-run{slot}", "APP_PORT":
"{port}"}` with `port_base`. `push` and `auto` stay off until the owner
wants them.

### M6: the Runs section of the TUI, and the M5 review findings

Code: `internal/app/views/beads_runs.go` (the section's state, loads and
jumps), `beads_runs_render.go` (rows and the detail of a run), the Beads
view's files (`beads.go`, `beads_keys.go`, `beads_render.go`),
`FlowsView.SelectFlow` (`flow.go`), the jump in `internal/app/beads.go`;
`internal/service/local/feature_shell.go` (the project commands and their
kill at a stop), `feature_land_hook_heads.go` (a hook that moves HEAD).
Numbers go on from M5.

**The Runs section (section 8)**

120. **It only shows.** Section 8 gives the TUI the list, the detail on
    `enter`, `a` and `r`, and leaves starting a run, its flows, the land and
    the abandon to the CLI and the orchestrator "on purpose". So the view
    has no action that changes a run, and no confirm dialog: the detail
    shows the next command for the run's state (`ready_to_land`: `singl
    feature land --run fr2 --dry-run`, then without `--dry-run`;
    `land_failed`: do what the reason says, then land; `stopped`: the failed
    beads and that the owner decides; `waiting`: what it waits for;
    `active`: `feature wait` while a flow works, else the ready beads), and
    runs none.
121. **Which runs.** The runs of the view's target: the project in project
    mode, and in repo mode every project that has the repo (as `feature
    list --repo`). Runs that have not ended; with the issue filter `all`
    also the ended ones (`landed`, `abandoned`), which would else pile up.
    Section 8 does not say; the filter key `f` is reused rather than a new
    key. With no run there is no section (no empty line above the issues).
    A list that fails is one line with the error; the issues still show.
    `j`/`k` move over the runs and the issues as one list (`k` on the first
    issue goes to the last run); the cursor starts on the issues.
122. **Progress needs no bd.** Section 8's row has "progress `5/8`"; the M6
    task also asks for the beads in flow, waiting and waiting for a decision.
    `feature list` runs no bd, so the run record now keeps the counts of the
    states of its scope as of the last time the scope was computed
    (`run.counts`; `Run.Apply` sets state, progress and counts in the four
    places that set the first two before). `feature list --json` has them as
    `counts` (added; `progress` is as it was). A run from before M6 has none
    until its next sweep, and its row shows `done/total` only. A row reads
    `fr2 active x-e1 ▶ f44 3/8 done · 1 in flow · 2 waiting · 1 need a
    decision · 1 held  feat/…`; the id, state, target and live flow come
    first, so that a narrow terminal (80 columns) cuts the progress text and
    the branch, not them. The live flow has a column of its own when a row
    on screen has one, so the progress lines up (changed after the M6
    review, note 131).
123. **The detail is `feature status`**, so it syncs the run with bd first
    (claims and releases, as the CLI and the 30 s sweep do). It is fetched
    on `enter` and `r` only, not on a timer. Its order: the run line,
    branch and workflow dir, the counts, `Runtime:` (note 109), scope and
    release errors, `Default branch moved`, the next command; then **the
    last land first**, because when it failed its reason is what to read
    (outcome, step, attempt, "started by the daemon" for `land.auto`, the
    reason, per repo the update, conflicts, hooks, merge and push, the
    check's exit and the last 5 lines of its output, the closed beads, the
    workflow); then the graph in layers with a state icon per bead (`✓`
    closed or landed, `●` done on the branch, `▶` in a flow, with the flow,
    `○` ready, `◆` needs a decision, `⊘` held or held by another run, `✗`
    failed, `·` waiting) and the needs that are not finished; the carried
    beads; the flows (the live one marked, the commit step, `not settled`);
    the scope changes.
124. **Jumps.** `a` shows the run's live flow (`live_flow` of `feature
    list`) in the Flows view. In the detail of a run with no live flow it
    takes the run's last flow and says so; on the list it says that there
    is none. `A` (not in section 8; the M6 task asks for a jump to the
    agent) opens, in the Agents view, the newest agent of that flow: the
    last step of its tree that has an agent. The jump is a new message,
    `OpenFlowMsg`, handled next to the Beads view's other messages in
    `internal/app/beads.go`; `router.go`, `app.go` and the shared components
    are not changed. The Flows view keeps a filter: a flow that the filter
    hides is not selected.
125. **The issue tag** (`fr2·on-branch`, `fr2·in-flow`, `fr2·queued`,
    `fr2·failed`) comes from the bead's `singl.run` and `singl.state` in bd,
    with the rule of note 9 (in progress, held by `singularity` or nobody,
    not `abandoned` or `landed`). The `in_flow` write is best effort (note
    59), so the tag can be behind the run's record, which the detail shows.
126. **Not done:** mouse handling (the Beads view has none; the branch
    `feat/tui-mouse` reworks it), and a live refresh: the section loads with
    the issues (switching to the view, `r`, `f`), not on the stream tick as
    the Flows view does.

**The three M5 review findings**

127. (a) **A hook that commits fails.** Before and after each `run` hook the
    daemon reads each worktree's HEAD (branch and commit), as it reads `git
    status` (note 111). A move (a commit, a reset, a checkout) fails the
    hook, also with exit 0 and a clean status: `moved` in its result names
    the repo, before, after and the new commits (at most 50; when they
    cannot be listed, the commit HEAD is at counts), its output says so, and
    the land is `hook_failed` with nothing merged and no check run. The
    commits are not taken off (as note 111 leaves changed files): instead a
    new land, and its dry run, refuse while the run's branch has one of them
    (`git merge-base --is-ancestor`), with the commits, `git log`, and `git
    reset --keep <the commit before the hook>` "when nothing came after
    them". A change that is wanted comes back with an update flow, under
    review. Only the last land's record is read; a refused land does not
    replace it (note 73). A commit that git no longer knows is not on the
    branch. The markdown says `hook X FAILED: it moved HEAD in N
    worktree(s)`.
128. (b) **A stop of the daemon kills the project commands.** Setup,
    teardown, hooks and check run through one tracker
    (`feature_shell.go`), which starts each command under its lock and
    records it; the daemon's stop of the run sweeper (`startRunSweeper`'s
    stop, before the queue and the engine stop) calls `StopCommands`, which
    kills every recorded process group and starts no command after. A
    command that was killed (or not started) at a stop writes no result, so
    the next daemon sees what it sees after any stop: a setup that started
    and did not end is ended as "the daemon stopped while it ran" and not
    run again (notes 102, 118), a teardown runs again (note 133); a land stays `landing` and is
    recovered as `interrupted` with nothing merged (note 82), not as
    `check_failed`. A start whose setup the stop killed runs no teardown and
    no undo; it answers that the run is kept and needs `feature abandon`.
    **The limit:** only a stop that runs the daemon's shutdown kills (SIGTERM,
    SIGINT, `singularity daemon stop` within its 10 s). After a SIGKILL or a
    crash the groups run on, and the next daemon ends a cut setup as failed
    and lets `abandon` run the teardown while that setup may still run. To
    close that, the record would keep the process group id and the restart
    would wait while the group lives; with pid reuse that can wait for an
    unrelated group. Not done (open point below).
129. (c) **`feature flow` is refused while the run's setup runs** (this
    changes the last sentence of note 117 and of note 102): bead flows,
    update flows, `flow continue`, `flow retry-step` and the commit-step
    retry of a run flow, with "its setup runs now", as abandon and land.
130. Test time: `go test -race -count=1 ./cmd/singl/` takes 304 s on this
    host with M6's tests and the real-bd tests (default timeout 600 s).

### After M6: the M6 review findings and a walk-through

Code: `beads_runs_render.go` (rows, hook lines), `feature_runtime.go` (a
cut-off teardown), `feature_land_hooks.go` (the reason of a hook that
committed), `feature_land.go` (the dry run's check), `cmd_feature_view.go`
and `cmd_help_feature.go`, `run_goal.go`, prime.md step 2d. Numbers go on
from M6.

**The seven minor findings of the M6 review**

131. (a) **The live flow shows at 80 columns.** A run row is id, state,
    target, `▶ <flow>`, progress, branch (note 122 changed). Before, the
    flow came after the branch and an 80-column terminal always cut it.
132. (b) **A hook's line says why it failed**, in the TUI as in the CLI:
    `it moved HEAD in N worktree(s)`, `it changed N path(s)` (each with the
    exit), `it timed out`; else `FAILED (exit N)`. The CLI's markdown now
    also says `it timed out` (it said `exit -1`).
133. (c) **A teardown that a stop cut off runs again.** `StopCommands`
    kills a teardown that runs, as any project command (note 128). Its
    record stays "started, not ended", so the slot stays held
    (`TeardownPending`). Before, the next daemon ended such a teardown as
    "stopped while it ran" without running it, and so freed the slot while
    the stack of the cut teardown could still be up. Now the next run of
    the teardown (the sweep for an ended run, note 119; `abandon` for a run
    whose start's undo was cut) runs it again from the start, with a log
    line, and the slot is free once that run has ended, whatever its exit.
    The workflow stays until then, as the teardown runs in it (note 140).
    A setup is still not run again (note 118). **So a teardown must be safe
    to run twice** (`docker compose down`, `make clean` are). The limit of
    note 128 stays: after a SIGKILL the old teardown may still run while the
    new one starts.
134. (d) **A hook's commits come off before any update flow.** prime.md
    step 2d.8 and the `hook_failed` reason now say: report the commits to
    the owner, and start no update flow (no flow at all) before the owner
    has taken them off; `feature land --dry-run` names them and the `git
    reset --keep` to use. An update flow would commit on top of them, and
    the reset would then take its work off too.
135. (e) **The daemon's stop calls `StopCommands`** (tested in
    `internal/daemon/featureruns_test.go`): the stop of `startRunSweeper`
    calls it, with a sweeper and without one, and the local feature service
    has both methods, so the type assertions find them. That
    `stopRunSweeper` is in the daemon's shutdown sequence (`cmd.go`) is not
    under test: the daemon's `run` has no harness.
136. (f) **The jump in the app** (`internal/app/beads_test.go`):
    `OpenFlowMsg` shows the Flows view with that flow selected and loads its
    tree, not the first flow's.
137. (g) **`held` is counted** in the progress text (`2 held`), next to
    `held by another run`.

**The walk-through** (as the first user, in temp dirs: a test daemon with
its own `SINGULARITY_HOME`, `HOME` and projects.json; real bd 1.3.4; two
repos `api` and `web`; a stand-in `claude` on the test daemon's `PATH` that
wrote files named in the bead text, wrote the verdict, rejected once on
request, and committed in the commit step). Done: the worked example of
section 7.3 (another run on `it-a4` first; `beads graph` with the overlap
and the open decision; `feature start` with the runtime slot and setup;
the migration alone; a flow rejected at its round cap and `flow continue`;
the owner closes the decision and its answer is in the next goal; a
review finding as a new blocker of the target, which the next `status`
claims; `waiting` for the other run, which lands; the last bead;
`land --dry-run` with a CHANGELOG conflict; an update flow; `land` with
`hook_failed` from `ordered_prefix`; a second update flow that renumbers
the migration; `land`: hook, check, merge, close in order, teardown,
cleanup), one abandon (beads released, the bead with work keeps
`singl.run` and gets `abandoned`, teardown, slot free, `workflows remove`),
one `--auto-land` run whose check fails, an update flow with the check's
output in its goal, and the sweep's second auto land, the refusals of
step 2d (epic target, `--update` with `--beads`, a need not done, land of
an active run, a workdir outside, `flow start` in the workflow, a second
live flow, abandon with a live flow), and a restart of the test daemon
with the runs kept. Not walked: a real agent, the TUI (tests only),
`land.push` (the real-bd test pushes to a bare repo), a SIGKILL.

138. **What broke, and was fixed:**
    - The goal of a run flow said that beads held by **another run** "are
      done in later flows". Now: "are done elsewhere (in later flows, or by
      the run that holds them)".
    - A dry run's `check` in `--json` read `exit: 0`, like a check that
      passed. It now has `planned: true`, as the hooks have.
    - `feature status` did not say that the last land was an auto land; it
      now says `started by the daemon: land.auto`, as the TUI does.
    - Text that did not match the commands: the help said a failed auto
      land is "not retried" (it is, once the run is `ready_to_land` again);
      prime.md gave the close reason as `landed in main at <sha>` (it is per
      repo: `landed in api main at <sha>, web main at <sha> (…)`); prime.md
      said that an update flow's goal quotes the conflicts, which is true
      only after a real land (a dry run records nothing); the help's flow
      refusals lacked "the setup runs now" (note 129), its hooks lacked a
      hook that moves HEAD (note 127); a cut-off teardown runs again (133).
139. Test time: `go test -race -count=1 ./cmd/singl/` takes 322 s on
    this host (default timeout 600 s).
140. **A cut-off teardown keeps its workflow** (round 2 of the M6 review).
    Note 133 held only for an abandon that keeps the workflow: a land, an
    `abandon --remove-workflow` and a failed start's undo removed the
    workflow right after a teardown that a stop had cut off, so the next
    daemon's run of it found no workflow dir, ran nothing (exit -1, "the
    workflow dir ... is not there") and freed the slot, with the stack of
    the cut teardown perhaps still up. Now `teardown` says when a stop cut
    it, and then: the land's cleanup step answers "the daemon stops", so
    the run stays `landing` at `cleanup` and the next daemon finishes the
    land (note 82: the teardown again, then `workflows remove`, then
    landed); the abandon does not remove the workflow, even with
    `--remove-workflow`, and its warning says that the teardown runs again,
    the slot stays held, and the workflow is to be removed once `feature
    status` shows the teardown ended; the start does not undo, keeps the
    run (its failed setup refuses flows and lands, note 118) and says to
    end it with `feature abandon --remove-workflow`, which runs the
    teardown again before the workflow goes. Tests:
    `TestFeatureRuntimeStopKillsTeardown` (both abandon modes),
    `TestFeatureRuntimeStopKillsLandTeardown`,
    `TestFeatureRuntimeStopKillsUndoTeardown`. prime.md and the help say
    so.

### State of the plan

**Built** (M1–M6, and the fixes after M6, notes 131–140): `beads graph`;
the run record, its store and the live scope (sections 2.1–2.7); `feature
start`, `flow` (bead and update flows), `status`, `wait`, `land`,
`abandon` and `list` (sections 3.1–3.9); the changes of section 4
(`--base local`, `flow start`/`queue add` refused in a run's worktree,
mark on branch, the agent env and paragraph); the `feature_runs` config of
section 5 with runtime slots, env, setup, teardown and `exclusive`;
lessons (a)–(e) of section 6 (land on the merged tree, update flows with
merge rules, pre-land hooks with `ordered_prefix`, decision beads, runtime
resources); the orchestrator text of section 7 in prime.md and SKILL.md;
the TUI of section 8. The worked example of section 7.3 runs from end to
end against real bd 1.3.4 and a test daemon (note 138's walk-through), with
a stand-in for the agents.

**Not built:** `land.after_land` (section 3.6 step 9) and `flow_defaults`
(note 108; a land warns when they are set); `feature land --dry-run
--check` (note 76); `exclusive` across projects (note 103); a
daemon-started orchestrator (section 11); land or abandon from the TUI
(note 120); a live refresh of the TUI's Runs section (note 126).

**Deviations that stand** (each note says why): waits-for read both ways
(notes 18, 47); a blocker on the epic target holds every child (48); more
refusals than the plan names (35, 43, 52, 74, 92, 94, 111, 117, 118, 127,
129); `--base local` always cuts from the local default branch (34); a
default branch that moves during a land stops it (`default_moved`) instead
of going back to the update (69); merge commits built without a worktree
(70); conflicts found before anything changes (72); the "fix flow for the
beads the failure points to" of section 7.1 step 8 is not possible (84);
hooks per repo with `dirs` relative to the repo (95); slots from 0, chosen
before the workflow is made, and freed by a teardown that ended, failed or
not (99, 133); `exclusive` names any step (103); auto lands in a goroutine
per project (114); `land.push` read at land time (105); start and abandon
wait as long as the setup or teardown runs (116); a setup that a stop cut
off is not run again, a teardown is, with its workflow kept and its
slot held until then (118, 133, 140); a hook that changes files
or moves HEAD fails, and its commits are not taken off by the daemon (111,
127); the TUI only shows, with the counts in the run record and the extra
key `A` (120–126); the goal names beads that another run holds as "done
elsewhere" (138).

**Open points for the owner:**

1. **How to read `waits-for`** (M1 note 18, M3 note 47). In bd, X
   `waits-for` Y gates X on Y's *children* (all closed, or with
   `any-children` one closed; no children: open), whatever Y's own status.
   The plan (sections 2.2, 2.4) reads it as "X needs Y". Today the graph's
   states, layers and cycles use the plan's reading, and `feature flow`
   takes a bead only when both readings allow it; the refusal says when
   they disagree. So a bead can wait longer than bd would make it wait,
   never shorter. To choose bd's reading, `flowReadiness` changes, and the
   graph's states and layers too. Decide before a project uses
   `waits-for` in a run's graph; a graph with only `blocks` and
   `parent-child` is not affected.
2. A blocker on the epic target holds every child in bd (48): keep bd's
   rule, or only the plan's for this case.
3. Leftovers of a failed flow (49): refuse a flow that does not take them
   while the tree is dirty?
4. `land.after_land` and `flow_defaults` (108), and `--dry-run --check`
   (76): wanted in a next version?
5. Commands of a daemon that was SIGKILLed run on (128, 133): record the
   process group and wait for it at the restart (with the pid-reuse risk),
   or keep the limit.
6. A hook's commits are taken off by hand (127, 134): should the daemon
   reset the branch to the commit before the hook itself?
7. Still not guarded (notes 45, 62): `agents spawn` into a run's worktree,
   `workflows remove` of a run's branch, and a `--bead` start that races a
   `feature start` on the same bead.
8. The TUI only shows (120): whether `feature land` or `abandon` (behind a
   confirm that shows the exact effect) should be reachable from it later.

**Before a real project uses feature runs** (what the owner sets or
checks; none of it is a code change):

- The installed daemon must be this build (`make install`, then a restart
  of the daemon); the owner does that, not a flow.
- A land merges into the **local** default branch, and where that branch
  is checked out (for looz: the main checkout, which is the live site) its
  files move by a fast-forward (note 71). Decide whether that is wanted
  there, or keep another branch checked out in the main checkout.
- `runtime.teardown` must be safe to run twice (133, 140); a setup that a
  stop cut off is not run again and needs an abandon (118).
- `check_timeout_secs` also bounds setup, teardown and hooks (default
  1800 s); a docker check may need more.
- Keep `land.push` and `land.auto` off until a few lands by hand went well.
- Only bd 1.3.4 is tested (Appendix A).
