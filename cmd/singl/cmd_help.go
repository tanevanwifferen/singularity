package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

// parseArgs parses a verb's flags. done=true means the caller must return
// the given code: 0 when the user asked for help (--help/-h — the flag
// package already printed the flag reference), 2 on an actual parse error.
func parseArgs(fs *flag.FlagSet, args []string) (code int, done bool) {
	err := fs.Parse(args)
	if err == nil {
		return 0, false
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0, true
	}
	return 2, true
}

// isHelpVerb reports whether the verb position asks for help: a bare noun
// invocation, `help`, `--help`, or `-h`.
func isHelpVerb(verb string) bool {
	return verb == "" || verb == "help" || verb == "--help" || verb == "-h"
}

// nounHelp prints the per-noun usage (verbs + flags) to stderr. It is the
// shared default case of every noun dispatcher: help requests exit 0,
// unknown verbs exit 2 with the same usage text.
func nounHelp(noun, verb string) int {
	usage, ok := nounUsage[noun]
	if !ok {
		fmt.Fprintf(os.Stderr, "no help available for %q\n", noun)
		return 2
	}
	if isHelpVerb(verb) {
		fmt.Fprint(os.Stderr, usage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "unknown %s verb: %q\n\n%s", noun, verb, usage)
	return 2
}

// nounUsage maps each noun to its verb + flag reference. Every verb also
// answers `--help` itself (via its flag set) with the same flag list.
var nounUsage = map[string]string{
	"beads": `Usage: singl beads <verb> [--project <handle> | --repo <path>] [flags]

Verbs:
  list     [--status S] [--priority P] [--label L ...] [--assignee A] [--limit N]
  ready    [--label L ...] [--assignee A] [--limit N]    issues with no open blocker
  show     --id <id>                                     one issue with dependencies and comments
  graph    --id <id> [--all-states] [--depth N]          the bead and everything it needs, in layers
                                                         (read-only)
  create   --title T [--description D] [--type bug|feature|task|epic|chore] [--priority 0-4]
           [--labels a,b] [--deps id,type:id] [--repo-name R]
  update   --id <id> [--status S] [--priority P] [--assignee A] [--title T] [--description D]
  close    --id <id> [--reason R] [--force]
  comment  --id <id> --body <text>
  dep add     --id <id> --on <id> [--type blocks]
  dep remove  --id <id> --on <id>
  status                                                 state, bd/bv versions, workspaces, counts
  install  [--viewer] [--run]                            print how to install bd (or bv) on this host;
                                                         --run executes it
  init     [--prefix P] [--run]                          print the bd init plan; --run executes it

Pass --project (or --repo) to every verb. Without either, the project of the
cwd's git root is used, which is meant for humans: a script or agent gets a
warning on stderr. Every answer names the project and the beads directory it
used (--json: project, beads_dir, resolved_from). install is about this host
and needs no project: without --project or --repo the three are empty.
`,
	"feature": `Usage: singl feature <verb> [flags]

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
           Creates the workflow, cut from the LOCAL default branch of every
           repo (default branch name: the project's feature_runs.branch_template,
           else feat/<target>-<title>), and claims every
           open bead of the scope that nobody holds. Not claimed, and listed
           with the reason: decision beads, beads that another run or actor
           holds, beads whose status is not open, and bd records that are no
           work (gates, messages, molecules, wisps).
           Refused with CONFLICT: a target that is closed, held or otherwise
           not claimable, or has a run already; a branch that exists; a cycle;
           with --no-overlap, any bead of the graph that another run holds.
           A start that fails leaves nothing behind. When the undo itself
           fails, the error names the run that is kept: abandon it.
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
           run that is not active, stopped or land_failed; a cycle.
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
           a conflict anywhere changes nothing anywhere); check (the
           project's feature_runs.check, in the workflow dir); merge into
           each LOCAL default branch, by land.merge_style: merge (a --no-ff
           merge commit, the default), squash or ff. The default branch moves
           only if it did not move since the update, and only to the commit
           of the branch that the check ran on; where it is checked out, that
           checkout must have no changes to tracked files, and its files move
           with it (a fast-forward that never overwrites an untracked or
           ignored file). Then the beads close in dependency order, the
           target last, and the workflow is removed (not with
           --keep-workflow). Nothing is pushed. A repo with no commits on the
           branch is skipped. --dry-run computes the merges with git
           merge-tree and changes nothing but a fetch. --no-check needs
           feature_runs.land.allow_skip_check. Exit 0 for outcome landed or
           would_land; 1 for refused, conflict, check_failed, merge_failed,
           default_moved, branch_moved, partial, close_failed or interrupted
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
           command fails and the run stays: run it again.

While a run lives, "flow start" and "queue add" are refused (CONFLICT) with a
--workdir inside its workflow, and --bead is refused for a bead it holds.

Configuration: the project's "feature_runs" block in projects.json (only
there): branch_template ({target}, {slug}), check, check_timeout_secs
(1800), land.merge_style, land.allow_skip_check, house_rules,
house_rules_file (read from the main checkout) and merge_rules. House rules
go into every goal of the run's flows: the project's, the file, then the
run's --rules-file. land.push, land.auto, land.hooks, land.after_land,
runtime and flow_defaults are not done by this version (a land warns).

start needs --project or --repo; the other verbs take them only as a check.
No feature verb uses the cwd, SINGL_REPO or .singl.json. Every verb accepts
--json (with project, beads_dir and resolved_from). Exit codes: 0 ok, 1
error, 2 usage error.
`,
	"agents": `Usage: singl agents <verb> [flags]

Verbs:
  list       [--full]                                     list all agents (compact JSON; --full adds task prompt)
  get        --id <id> [--last N] [--full]                one agent snapshot (+ last N output entries)
  spawn      --workdir <dir> --prompt <task> [--model M] [--effort low|medium|high]
             [--smart-route|--no-smart-route] [--max-turns N] [--timeout SECS]
             [--backend claude|pi|herdr]
  resume     --id <id> --message <text> [spawn flags]     new agent inheriting history
  kill       --id <id>                                    terminate the agent subprocess
  remove     --id <id>                                    drop the agent from the registry
  output     --id <id> [--offset N] [--tail N]            buffered output entries
  input      --id <id> --message <text>                   send input to a running agent
  wait       --id <id> [--id ...] [--timeout SECS] [--interval SECS] [--any]
                                                          block until agent(s) reach a terminal state
  wait-all   [--timeout SECS] [--interval SECS]           block until all active agents settle
  watch      --id <id>                                    stream live output (no --json)
  watch-all                                               stream all agents' events (no --json)
  chat       --id <id> --message <text>                   send input then stream the response (no --json)
  stats                                                   engine-wide counters

Smart routing (Sonnet picks model, effort and the display summary) is on by
default; --model / --effort override only that part of it, and it is skipped
only when both are pinned. --no-smart-route turns it off entirely.
`,
	"questions": `Usage: singl questions <verb> [flags]

An agent that needs a decision asks through its ask_questions tool, one or
more questions per call, and reports state "blocked" until every one of them
is answered. Nothing times out while it waits.

Verbs:
  list    [--agent <id>]                    open questions, plus answered ones whose agent
                                            still waits on another from the same call
  answer  --id <question-id> --message <text>
                                            answer one question; the agent continues once
                                            its last open question is answered
`,
	"queue": `Usage: singl queue <verb> [flags]

Verbs:
  add       --workdir <dir> --prompt <task> [--title T] [--after t1,t2] [--queue <id>]
            [--model M] [--effort low|medium|high] [--timeout SECS] [--backend claude|pi|herdr]
            [--use-worktree] [--context-file P ...] [--allowed-tools a,b]
            [--max-retries N] [--on-failure block|continue|abort-queue] [--priority N]
            [--smart-route[=bool]] [--no-smart-route]
  add       --workdir <dir> --bead <id> [--project <handle> | --repo <path>] [--prompt <extra>] [...]
                                                       task built from a beads issue, which is
                                                       claimed now, closed when the task succeeds
                                                       and commented on when it does not
                                                       (not with --use-worktree)
            Smart routing is on by default, same as agents spawn; in a
            --file document set "smart_route": false per task to opt out.
  add       --file <tasks.json>                        submit a whole DAG in one call
  list      [--queue <id>] [--state s1,s2 ...]         queued tasks
  show      --id <task-id>                             one task in full
  graph     [--queue <id>]                             dependency tree (ascii, or --json)
  wait      [--queue <id>] [--timeout SECS] [--interval SECS]
                                                       block until the queue drains
                                                       (exit 0 done, 1 failed/timeout)
  wait      --id <task-id> [--timeout SECS] [--interval SECS]
                                                       block until that one task settles
                                                       (exit 0 only when it is done; 1 failed,
                                                       cancelled, skipped, waiting_human or timeout)
  cancel    --id <task-id> | --queue <id>              stop one task, or a whole queue
  retry     --id <task-id>                             requeue a failed/cancelled/skipped/done task
                                                       (a done task's dependents that already ran
                                                       keep their stale results — this task's ID
                                                       does not change, so nothing re-triggers them;
                                                       for a flow step use "flow retry-step" instead,
                                                       which reopens the round so the flow rereads it.
                                                       In a feature run only the commit step of the
                                                       flow that worked last can be retried)
  answer    --id <task-id> --message <text>            answer every open question of a waiting_human task
                                                       with one text (one by one: singl questions answer)
  pause     --queue <id>                               stop dispatching new tasks
  resume    --queue <id>                               lift a pause
  queues                                               every queue with its state tallies
  remove    --queue <id>                               forget a drained queue and its state file
`,
	"flow": `Usage: singl flow <verb> [flags]

An adversarial review flow drives implement -> review -> fix rounds over one
working directory until a reviewer accepts the work or --max-rounds is hit.
It owns the queue "flow-<id>", so "queue list --queue flow-<id>" shows its
tasks and "agents output --id <agent>" shows a step's transcript.

Verbs:
  start   --workdir <dir> (--prompt <goal> | --jira <issue-key> | --bead <id>) [--review-prompt <text>]
          [--project <handle> | --repo <path>]   (with --bead only)
          [--max-rounds N] [--title T]
          [--model M] [--effort low|medium|high] [--timeout SECS] [--backend claude|pi|herdr]
          [--context-file P ...] [--allowed-tools a,b]
          [--reviewer-model M] [--reviewer-effort low|medium|high]
          [--smart-route[=bool]] [--no-smart-route]
          --jira fetches the issue (e.g. PROJ-123) and builds the goal and
          title from its summary and description; --prompt is required
          without it, and given alongside it is appended as extra
          instructions rather than replacing the issue's own text.
          --bead works the same way for a beads issue, except that the daemon
          builds the goal: it looks the bead up in the project that owns
          --workdir, sets it in_progress, closes it with the commit hash once
          the flow is accepted and its commit step is done, and comments on it
          if the flow ends rejected, errored or cancelled. Pass --project; a
          project that does not own --workdir is a usage error. --bead and
          --jira are mutually exclusive.
          Reviewer options default to the work options; --reviewer-* overrides
          only what it names. Smart routing is on by default, same as queue add,
          and is resolved separately for the work and the review step.
          There is no --use-worktree: every round must see the same tree, so
          create the worktree first and pass it as --workdir.
          --max-retries is rejected: no per-task retry count reaches the daemon.
  continue --id <flow-id> [--rounds N]
          Give a finished flow more rounds against the same goal, in the same
          work dir, under the same options — none of which can be respecified.
          Continuable from rejected, errored and cancelled; refused for an
          accepted flow (its work passed review) and for a pending or running
          one (cancel it or wait for it first).
          --rounds is how many MORE rounds to allow and defaults to 3; it is
          added to the flow's current cap, which may not pass 20 in total.
          Round numbering carries on, so a flow that stopped at round 3
          resumes at round 4 with the earlier rounds' findings in hand.
  list    [--state s1,s2 ...]                      flows with their round progress
  show    --id <flow-id>                           rounds, verdicts, findings and agent IDs
  tree    --id <flow-id>                           flow/round/step tree (ascii, or --json)
  wait    --id <flow-id> [--timeout SECS] [--interval SECS]
                                                   block until the flow settles
                                                   (exit 0 accepted, 1 rejected/errored/
                                                   cancelled/timeout)
  cancel  --id <flow-id>                           stop the flow and its unfinished tasks
  remove  --id <flow-id>                           forget a terminal flow (refused while live)
  retry-step --id <flow-id> --task <task-id>       redo a step of the current round, including
                                                   one that already finished done (find its
                                                   task ID with "flow tree --json"). Reopens the
                                                   round so the flow rereads the fresh result —
                                                   a retried work step gets re-reviewed, a
                                                   retried review's new verdict gets read — and
                                                   revives a terminal flow. Refused for a step
                                                   outside the current round or one that (or any
                                                   other task in the flow's queue, its commit
                                                   task included) is not done, failed, cancelled
                                                   or skipped yet: every round shares
                                                   one working directory with worktree isolation
                                                   off, so two live steps could edit it at once.

Every verb accepts --json. Exit codes: 0 ok, 1 error, 2 usage error.
`,
	"workflows": `Usage: singl workflows <verb> [flags]

Verbs:
  list      --project <handle>                                   persisted workflows
  create    --project <handle> --branch <name> [--base-dir D]    one worktree per repo
            [--base origin|local]   cut the branch from the fetched origin/<default> (default)
                                    or from the local default branch
  remove    --project <handle> --branch <name>                   tear the workflow down
  discover  --project <handle>                                   (streaming)
`,
	"branches": `Usage: singl branches <verb> [flags]

Verbs:
  list      [--repo P]
  checkout  --repo P --branch <name>
  create    --repo P --branch <name> [--start-point REF]
  delete    --repo P --branch <name> [--force]
  head      [--repo P]
  compare   --repo P --base <ref> --head <ref>
  merge     --repo P --branch <name>   merge a branch into the repo's default branch
`,
	"repos": `Usage: singl repos <verb> [flags]

Verbs:
  info  [--repo P]
  open  --path <dir>
  find  --path <dir>       find the enclosing git root
`,
	"diff": `Usage: singl diff <verb> [flags]

Verbs:
  workdir     [--repo P]                                  working-tree summary (staged + unstaged)
  branch      --repo P --base <ref> --head <ref>          file-level branch diff
  file        --repo P --base <ref> --head <ref> --file F text patch for one file
  staged      --repo P --file F                           staged diff for one file
  unstaged    --repo P --file F                           unstaged diff for one file
  merge-base  --repo P --base <ref> --head <ref>          common ancestor SHA
  all-repos   --project <handle>                          workdir summary for every repo
`,
	"commit": `Usage: singl commit <verb> [flags]

Verbs:
  suggest      [--repo P]                       AI one-line message (falls back to unstaged diff)
  generate     [--repo P]                       structured AI message (type/scope/subject/body)
  stage        --repo P --file F [--file F2 ...] | --all
                                                stage files into the index (git add)
  create       --repo P --message "..."         commit the staged changes, returns hash
  files        --repo P --hash <sha>            files touched by a commit
  diff         --repo P --hash <sha>            full diff of a commit
  file-diff    --repo P --hash <sha> --file F   one file's diff in a commit
  cherry-pick  --repo P --hash <sha>
  reset        --repo P --hash <sha> [--mode soft|mixed|hard]
  amend        --repo P --message "..."         rewrite the last commit's message
`,
	"mr": `Usage: singl mr <verb> [flags]

Verbs:
  title   --repo P --source <branch> --target <branch>   AI-generated MR title
  desc    --repo P --source <branch> --target <branch>   AI-generated MR description
  create  --repo P --source <branch> --target <branch> --title "..." [--desc "..."] [--reviewers a,b]
                                                          create MR via forge API
  cli     --repo P [--base <branch>]                      create MR via gh/glab CLI
`,
	"rebase": `Usage: singl rebase <verb> [flags]

Verbs:
  plan       --repo P --base <ref> --current <ref>   commits that would be rebased
  status     [--repo P]                               is a rebase in progress?
  continue   [--repo P]
  skip       [--repo P]
  abort      [--repo P]
  onto-main  [--repo P]                               streaming rebase onto origin/main
  todo       --repo P --base <ref> --current <ref>    AI-generated interactive-rebase todo
  context    --repo P --main <branch> [--conflicts f1,f2]
`,
	"stash": `Usage: singl stash <verb> [flags]

Verbs:
  list       [--repo P]
  get        --repo P --index N
  create     [--repo P] [--message "..."] [--untracked]
  apply      --repo P --index N [--pop]
  pop        --repo P --index N
  drop       --repo P --index N
  clear      --repo P
  list-all   --project <handle>
  all        --project <handle> [--message "..."] [--untracked]   stash in every repo
  apply-all  --project <handle> [--pop] [--message "..."]
`,
	"sync": `Usage: singl sync <verb> [flags]

Verbs:
  fetch            [--repo P] [--remote R]     (streaming)
  pull             [--repo P]                  (streaming)
  push             [--repo P] [--force]        (streaming)
  pull-rebase      [--repo P]                  (streaming)
  set-upstream     [--repo P] [--remote R]
  upstream-status  [--repo P]
  last-fetch       [--repo P]
  all              --project <handle> [--force]
`,
	"pipeline": `Usage: singl pipeline <verb> [flags]

Verbs:
  status  [--repo P] [--branch <name>]   CI pipeline status (all tracked branches if no --branch)
`,
	"project": `Usage: singl project <verb> [flags]

Verbs:
  list                                        configured project keys
  load          --name <key>                  load a project, returns its handle
  status        --project <handle>
  info          --project <handle>
  refresh       --project <handle>
  update        --project <handle> [--dir <path>]   rescan for repos added/removed/moved on disk
                                              (default --dir: the project's stored root) and
                                              reconcile every workflow's worktrees to match;
                                              safe to rerun. Agents in a removed worktree are
                                              stopped first; dirty worktrees and remote
                                              branches are never deleted.
  branch-check  --project <handle> --branch <name>
  context       --project <handle>
  workflows     list|create|remove|discover   alias for the "singl workflows" noun
`,
	"forge": `Usage: singl forge <verb> [flags]

Verbs:
  info                   detected forge (provider, API URL, user) without token
  auth                   full auth detection result
  provider  [--repo P]   provider for one repo's origin remote (github/gitlab/gitea)
`,
	"jira": `Usage: singl jira <verb> [flags]

Verbs:
  search   --jql <query> [--max N]
  get      --key PROJ-123
  mine     [--project KEY]
  create   --project KEY --summary "..." [--type Task] [--desc "..."] [--priority P]
  update   --key PROJ-123 --field <name> --value <v>
  comment  --key PROJ-123 --body "..."
  link     --from PROJ-1 --to PROJ-2 --type blocks
  ai       refine|stories|review ...   AI workflows that spawn an agent
`,
}
