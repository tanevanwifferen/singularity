package main

// featureHelp is `singl feature --help`; it is long, so it has a file of
// its own.
const featureHelp = `Usage: singl feature <verb> [flags]

A feature run binds one target bead (usually an epic) to one workflow: one
branch with a worktree per repo. Its scope is the target and every bead the
target needs, directly or transitively, as "beads graph" shows it. The run
claims those beads: in_progress, assigned to singularity.

The run is built by flows, one at a time, each for one or more beads. A bead
that a flow finished is "done on the branch": it stays in_progress in bd, with
the label singl:on-branch, and counts as done for the rest of the run. When
the target is done, the run is ready_to_land, and "feature land" merges it
into the local default branch of each repo and closes its beads.

Verbs:
  start    --target <bead> (--project <handle> | --repo <path>)
           [--branch B] [--base-dir DIR] [--rules-file PATH] [--no-overlap]
           [--auto-land]
           Creates the workflow, cut from the LOCAL default branch of every
           repo (default branch name: the project's feature_runs.branch_template,
           else feat/<target>-<title>), and claims every
           open bead of the scope that nobody holds. Not claimed, and listed
           with the reason: decision beads, beads that another run or actor
           holds, beads whose status is not open, and bd records that are no
           work (gates, messages, molecules, wisps).
           Refused with CONFLICT: a target that is closed, held or otherwise
           not claimable, or has a run already; a branch that exists; a cycle;
           with --no-overlap, any bead of the graph that another run holds;
           no free runtime slot. With the project's runtime block the run
           takes the lowest free slot and its env, and runtime.setup runs
           once in the workflow dir (a failed setup fails the start, and the
           teardown runs). The command waits for the setup, up to
           check_timeout_secs; Ctrl-C stops the wait only. A run whose setup
           a daemon stop cut off takes no flow and does not land: abandon
           it. --auto-land: the daemon lands the run by itself
           when it is ready_to_land, as the project's land.auto does.
           A start that fails leaves nothing behind. When the undo itself
           fails, or a daemon stop cut off the teardown after a failed setup,
           the error names the run that is kept: abandon it.
  flow     --run <id> --beads a,b [--prompt <extra>] [--workdir <dir in the workflow>]
           [every other flag of "flow start", but no --jira and --bead]
           Starts one adversarial review flow for these beads. The daemon
           builds the goal from the beads, what is on the branch already, the
           beads left for later and the run's house rules. Each bead must be
           ready or failed, or need only beads that are done or in --beads. It
           must be ready by the rule of the graph and by that of bd; the
           refusal says when the two disagree. Refused with CONFLICT: another
           flow of the run is live or its outcome is not written yet; a bead
           that is closed, needs_decision, blocked_by_run, held, in_flow or
           done_on_branch, or that the run does not hold; the epic target; a
           run that is not active, stopped or land_failed; a run whose setup
           runs now; a cycle.
           The reviewer judges each bead: met, not_met or not_attempted. An
           accept with a not_met or missing bead, or with every bead
           not_attempted, counts as a reject. After the commit step the met
           beads are done_on_branch and the others are ready again. A flow
           that fails, or makes no commit, leaves its beads failed.
           "flow continue" on such a flow moves them back to in_flow; when
           another flow has worked since, only commits made after that count.
           Of a run flow's tasks, "queue retry" takes only the commit step of
           an accepted flow, and only until another flow of the run starts or
           goes on. "queue remove" of a run flow's queue waits until the
           flow's end is written.
  flow     --run <id> --update [--prompt <extra>] [flags of "flow start"]
           An update flow: no beads. Its agent merges the local default
           branch into the run's branch (not committed), resolves conflicts
           by the project's feature_runs.merge_rules, and makes the land check
           pass; the reviewer reviews that, and the commit step commits the
           merge. The goal quotes the last land's failure. Allowed while the
           run is active, waiting, stopped, ready_to_land or land_failed.
  land     --run <id> [--dry-run] [--keep-workflow] [--no-check] [--no-wait]
           Lands a ready_to_land run (or retries a land_failed one), one land
           per project at a time (another waits; --no-wait: CONFLICT). Steps:
           preconditions (no live flow or agent in the workflow, clean
           worktrees, every bead of the scope done, no open decision);
           update (each local default branch merged into the run's branch;
           a conflict anywhere changes nothing anywhere); hooks (the
           project's land.hooks in each repo's worktree: a command, or the
           builtin ordered_prefix, which refuses a new numbered entry of a
           directory that is not above the highest number there on the
           default branch; they only detect: a hook that changes a
           worktree or moves HEAD fails, even with exit 0, and a new land
           refuses while the branch has a commit a hook made); check (the project's
           feature_runs.check, in the workflow dir, with the run's env);
           merge into
           each LOCAL default branch, by land.merge_style: merge (a --no-ff
           merge commit, the default), squash or ff. The default branch moves
           only if it did not move since the update, and only to the commit
           of the branch that the check ran on; where it is checked out, that
           checkout must have no changes to tracked files, and its files move
           with it (a fast-forward that never overwrites an untracked or
           ignored file). Then, only with land.push, each merge commit is
           pushed to origin (never forced); the beads close in dependency
           order, the target last; runtime.teardown runs; and the workflow
           is removed (not with --keep-workflow). A repo with no commits on the
           branch is skipped. --dry-run computes the merges with git
           merge-tree, runs no hook or check (both "planned": true), and
           changes nothing but a fetch. --no-check needs
           feature_runs.land.allow_skip_check. Exit 0 for outcome landed or
           would_land; 1 for refused, conflict, hook_failed, check_failed,
           merge_failed, default_moved, branch_moved, partial, push_failed,
           close_failed or interrupted
           (run it again after the fix: a land goes on from what is merged).
           Each repo is verified before the first default branch moves. While
           part of a run is merged it takes no bead flow and no abandon; a
           conflict or failed check in the repos left is fixed with
           'feature flow --update', which leaves the merged repos alone.
           When all is merged and only the close and cleanup are left, a
           land refuses commits made on the branch after the merge and,
           without this call's --keep-workflow, a dirty worktree: the
           cleanup force-removes the worktrees and the branch.
  wait     --run <id> [--timeout SECS] [--interval SECS]
           Blocks until the run's current flow (the live one, else the one
           that worked last) has ended and its beads are marked. Exit 0 idle;
           1 flow_failed, waiting_human or timeout.
  status   --run <id>
           The graph of the target with the run's own states, plus what to
           look at next, the scope changes since the start and, per repo, how
           many commits the default branch has that the run's branch lacks
           (--json: run.default_moved). It also brings the claims up to date,
           as the daemon does every 30 s: a bead that joins the scope is
           claimed ("added since start"), one that leaves it is released.
  list     [--project <handle> | --repo <path>] [--state s1,s2 ...]
           The runs as last updated. States: active, waiting, stopped,
           ready_to_land, landing, land_failed, landed, abandoned.
  abandon  --run <id> [--remove-workflow]
           Gives the claimed beads their prior status and assignee back and
           ends the run. The branch and worktrees are kept, and the answer has
           the command that removes them. --remove-workflow runs it: that
           deletes the branch, locally and on origin, and uncommitted changes.
           It asks first on a terminal. When a bead cannot be released, the
           command fails and the run stays: run it again. runtime.teardown
           runs once (the command waits for it); then the slot is free. A
           teardown that a daemon stop cut off runs again after the restart,
           and the slot stays held until it has ended; the workflow is kept
           for it, also with --remove-workflow. A land whose teardown a stop
           cut off stays landing, and the next daemon finishes it.
           Refused while the run's setup still runs (its start has not
           answered yet).

While a run lives, "flow start" and "queue add" are refused (CONFLICT) with a
--workdir inside its workflow, and --bead is refused for a bead it holds.

Configuration: the project's "feature_runs" block in projects.json (only
there): branch_template ({target}, {slug}), check, check_timeout_secs
(1800; it also bounds hooks, setup and teardown), land.merge_style,
land.allow_skip_check, land.hooks ([{name, run | builtin: ordered_prefix
with dirs, repos}]), land.push (off by default), land.auto (merge when
green; needs a check; a failed auto land is not retried until the run is
ready_to_land again, e.g. after an update flow), house_rules,
house_rules_file (read from the main checkout), merge_rules, and runtime:
slots, env ({slot}, {port} = port_base + slot*port_step, {run},
{branch_slug}; BEADS_DIR and SINGL_* are refused), setup, teardown and exclusive (steps among setup, hooks,
check and teardown that run one at a time in the project). The env goes to
every agent of the run's flows and to setup, teardown, hooks and check,
with SINGL_RUN, SINGL_BRANCH, SINGL_WORKFLOW_DIR and SINGL_SLOT. House
rules go into every goal of the run's flows: the project's, the file, then
the run's --rules-file. land.after_land and flow_defaults are not done by
this version (a land warns).

start needs --project or --repo; the other verbs take them only as a check.
No feature verb uses the cwd, SINGL_REPO or .singl.json. Every verb accepts
--json (with project, beads_dir and resolved_from). Exit codes: 0 ok, 1
error, 2 usage error.
`
