package flow

import (
	"fmt"
	"strings"
)

// This file composes the three prompts a flow's steps run under. The builders
// are pure — flow values in, string out, no filesystem and no daemon — so the
// exact text is assertable in a test, which matters more here than anywhere
// else in the package: ReviewPrompt is the other half of ParseVerdict's
// contract, and a drift between the two is a review attempt burned per round.
//
// The idiom (a strings.Builder, sectioned with markdown headings) is
// internal/jira/prompts.go's, deliberately.

// ImplementPrompt is round 1's work task: do the flow's Goal, verbatim, in the
// flow's WorkDir. Nothing about review is mentioned — an implementer told it
// will be graded writes for the grader.
func ImplementPrompt(f *Flow) string {
	var b strings.Builder

	b.WriteString("You are implementing a change in an existing codebase.\n\n")
	writeWorkInput(&b, f)
	writeGoal(&b, f.Goal)
	writePlan(&b, f.Plan)
	fmt.Fprintf(&b, "## Working directory\n\n%s\n\n", f.WorkDir)
	b.WriteString("All work happens in that directory. Do not create a branch or a worktree.\n\n")
	writeNoCommit(&b)

	b.WriteString("## When you are done\n\n")
	b.WriteString("Report what you changed: the files you touched and, for each, what changed and\n")
	b.WriteString("why. Say plainly what you did not do, and name anything you left unfinished or\n")
	b.WriteString("were unsure about.\n")

	return b.String()
}

// FixPrompt is round N>1's work task. prior holds every settled round in
// order, so prior[len(prior)-1] is the round that was just rejected and whose
// findings are the work; the earlier ones contribute a one-line summary each,
// which is what stops a fixer from undoing a fix made two rounds ago.
//
// Reviewer transcripts are deliberately absent: a verdict is bounded, a
// transcript is not, and a fresh fixer inherits nothing else either.
func FixPrompt(f *Flow, prior []*Round) string {
	var b strings.Builder

	round := len(prior) + 1
	fmt.Fprintf(&b, "You are fixing review findings on a change in an existing codebase. This is round %d.\n\n", round)
	writeWorkInput(&b, f)
	writeGoal(&b, f.Goal)
	writePlan(&b, f.Plan)
	fmt.Fprintf(&b, "## Working directory\n\n%s\n\n", f.WorkDir)
	b.WriteString("The work from the previous rounds is already in that directory. Fix it in place.\n\n")
	writeNoCommit(&b)

	if len(prior) > 1 {
		b.WriteString("## Earlier rounds\n\n")
		for _, r := range prior[:len(prior)-1] {
			fmt.Fprintf(&b, "- %s\n", roundSummaryLine(r))
		}
		b.WriteString("\nThose findings were already addressed. Do not undo those fixes.\n\n")
	}

	b.WriteString("## Findings to fix\n\n")
	var last *Round
	if len(prior) > 0 {
		last = prior[len(prior)-1]
	}
	if last != nil && last.Verdict != nil && last.Verdict.Summary != "" {
		fmt.Fprintf(&b, "The reviewer's summary: %s\n\n", last.Verdict.Summary)
	}
	if last == nil || last.Verdict == nil || len(last.Verdict.Findings) == 0 {
		b.WriteString("(the reviewer recorded no specific findings)\n\n")
	} else {
		for i, fd := range last.Verdict.Findings {
			fmt.Fprintf(&b, "%d. [%s] %s\n   %s\n", i+1, fd.Severity, findingLocation(fd), fd.Detail)
		}
		b.WriteString("\n")
	}

	b.WriteString("Address every blocker and major finding. Address the minor ones too unless doing\n")
	b.WriteString("so would conflict with the goal or with a fix from an earlier round — if you\n")
	b.WriteString("skip one, say which and why.\n\n")
	b.WriteString("If you believe a finding is wrong, do not silently ignore it: say so in your\n")
	b.WriteString("report and explain why the current code is correct.\n\n")

	b.WriteString("## When you are done\n\n")
	b.WriteString("Report what you changed: the files you touched and, for each, what changed and\n")
	b.WriteString("which finding it addresses. Name any finding you did not address.\n")

	return b.String()
}

// ReviewPrompt is a round's review task. verdictPath is the absolute path in
// the daemon state directory — never the work tree, which an agent may be
// told to commit — that the daemon will read the verdict back from.
//
// base is the commit the flow's work started from ("" when the work dir is not
// a git repository). The prompt is fixed when the round is submitted, before
// the work step runs, so it cannot say whether the work step committed; it
// gives the reviewer the range to look at either way.
//
// The schema spelled out below is exactly what ParseVerdict accepts; change
// one and change the other.
func ReviewPrompt(f *Flow, verdictPath, base string) string {
	var b strings.Builder

	b.WriteString("You are reviewing a change another agent just made in an existing codebase.\n")
	b.WriteString("You are an adversarial reviewer: your job is to find what is wrong with the\n")
	b.WriteString("work, not to be agreeable about it.\n\n")
	writeNoUserInput(&b)

	b.WriteString("## What was asked of the implementer\n\n")
	b.WriteString(strings.TrimSpace(f.Goal))
	b.WriteString("\n\n")

	fmt.Fprintf(&b, "## Working directory\n\n%s\n\n", f.WorkDir)
	b.WriteString("The change is in that directory. Read the code as it stands now; `git diff` and\n")
	b.WriteString("`git status` will show what is uncommitted.\n\n")
	if base != "" {
		fmt.Fprintf(&b, "The work started from commit %s. The implementer was told not to commit but may\n", base)
		b.WriteString("have anyway, so review the whole change since that commit, not only the\n")
		b.WriteString("uncommitted part: `git log` over that range lists any commits it made, and\n")
		fmt.Fprintf(&b, "`git diff %s` shows committed and uncommitted changes together (`git status`\n", base)
		b.WriteString("adds untracked files). A clean working tree with commits on top of that commit\n")
		b.WriteString("is the work, not an empty change — review those commits.\n\n")
	}

	if rg := strings.TrimSpace(f.ReviewGoal); rg != "" {
		b.WriteString("## Extra review focus\n\n")
		b.WriteString(rg)
		b.WriteString("\n\nWeigh this alongside the goal above; it narrows your attention, it does not\n")
		b.WriteString("replace the rest of the review.\n\n")
	}

	b.WriteString("## Your task\n\n")
	b.WriteString("Judge whether the work does what was asked, correctly. Look for defects that\n")
	b.WriteString("matter: wrong behaviour, unhandled cases, broken or missing tests, and parts of\n")
	b.WriteString("the goal that were not implemented. Do not raise matters of taste as defects.\n")
	b.WriteString("Do not modify the code — you review, you do not fix.\n\n")

	b.WriteString("## Output — this is mandatory\n\n")
	fmt.Fprintf(&b, "Write your verdict as JSON to this absolute path:\n\n%s\n\n", verdictPath)
	b.WriteString("Write it with the Bash tool:\n\n")
	fmt.Fprintf(&b, "```\ncat > %s << 'VERDICT_EOF'\n{ ... }\nVERDICT_EOF\n```\n\n", verdictPath)
	b.WriteString("The file must contain valid JSON and nothing else — no markdown fences, no\n")
	b.WriteString("commentary before or after it. The schema:\n\n")
	b.WriteString("```json\n")
	b.WriteString("{\n")
	b.WriteString("  \"verdict\": \"reject\",\n")
	b.WriteString("  \"summary\": \"Retry-After parsing ignores the HTTP-date form.\",\n")
	b.WriteString("  \"findings\": [\n")
	b.WriteString("    {\"severity\": \"blocker\", \"file\": \"internal/http/retry.go\", \"line\": 88,\n")
	b.WriteString("     \"detail\": \"strconv.Atoi on a Retry-After that may be an HTTP-date: returns 0 and retries immediately.\"},\n")
	b.WriteString("    {\"severity\": \"minor\", \"file\": \"internal/http/retry_test.go\",\n")
	b.WriteString("     \"detail\": \"No test covers the date form.\"}\n")
	b.WriteString("  ]")
	writeBeadsSchema(&b, f.BeadIDs)
	b.WriteString("\n}\n")
	b.WriteString("```\n\n")

	b.WriteString("Rules for the fields:\n\n")
	fmt.Fprintf(&b, "- `verdict` is required and must be exactly %q or %q. No other word is accepted.\n",
		DecisionAccept, DecisionReject)
	b.WriteString("- `summary` is one sentence saying why.\n")
	fmt.Fprintf(&b, "- `severity` is required on every finding and must be one of %q, %q or %q.\n",
		SeverityBlocker, SeverityMajor, SeverityMinor)
	b.WriteString("- `file` is a repository-relative path. `line` is 1-based and may be omitted when\n")
	b.WriteString("  the finding is about a file as a whole or about the change in general.\n")
	b.WriteString("- `detail` says what is wrong and, where it is not obvious, what would be right.\n")
	fmt.Fprintf(&b, "- A %q verdict MUST carry at least one finding. A rejection with an empty\n", DecisionReject)
	b.WriteString("  `findings` list gives the next round nothing to work from and is discarded.\n")
	fmt.Fprintf(&b, "- Do not %s while raising a %s or %s finding: that contradicts itself and is read\n",
		DecisionAccept, SeverityBlocker, SeverityMajor)
	fmt.Fprintf(&b, "  as a %s. Accept with no findings, or with %s findings only.\n",
		DecisionReject, SeverityMinor)
	writeBeadsRules(&b, f.BeadIDs)
	b.WriteString("\nWriting this file is the only way your decision is recorded. If it is missing or\n")
	b.WriteString("malformed, your review does not count.\n")

	return b.String()
}

// PlanPrompt is the flow's one-off planning task, run before round 1 when
// EnablePlanning is set. It runs read-mostly — refine the goal into a
// concrete approach by reading the codebase, not by writing to it — and its
// output becomes the ## Plan section ImplementPrompt and FixPrompt fold in,
// so every later step sees the same refinement the same way every fixer sees
// the same Goal.
func PlanPrompt(f *Flow, planPath string) string {
	var b strings.Builder

	b.WriteString("You are planning a change to an existing codebase, before any of it is\n")
	b.WriteString("written. Your job is to refine the goal below into a concrete implementation\n")
	b.WriteString("approach — not to make the change yourself.\n\n")
	writeNoUserInput(&b)
	writeGoal(&b, f.Goal)
	fmt.Fprintf(&b, "## Working directory\n\n%s\n\n", f.WorkDir)
	b.WriteString("Read the codebase as needed to ground the plan in what is actually there: the\n")
	b.WriteString("files and functions involved, existing patterns to follow, and any constraints\n")
	b.WriteString("or edge cases the goal does not spell out. Do not modify any files.\n\n")

	b.WriteString("## Output — this is mandatory\n\n")
	fmt.Fprintf(&b, "Write your plan, in markdown, to this absolute path:\n\n%s\n\n", planPath)
	b.WriteString("Write it with the Bash tool:\n\n")
	fmt.Fprintf(&b, "```\ncat > %s << 'PLAN_EOF'\n...\nPLAN_EOF\n```\n\n", planPath)
	b.WriteString("Cover the approach, the files you expect to touch and what changes in each,\n")
	b.WriteString("and any open questions or risks the implementer should watch for.\n\n")
	b.WriteString("Writing this file is the only way your plan reaches the implementer — nothing\n")
	b.WriteString("else you write is read.\n")

	return b.String()
}

// CommitPrompt is the one-off task submitted the moment a round's verdict is
// accept: the implement/fix prompts above tell every work step not to commit
// (so a reviewer always reads a clean uncommitted diff), which means nothing
// ever commits the work the flow just spent rounds getting right. This is
// that missing step, run once, after acceptance.
func CommitPrompt(f *Flow) string {
	var b strings.Builder

	b.WriteString("A change in this repository was just reviewed and accepted. Your job is only\n")
	b.WriteString("to commit it — do not modify the code.\n\n")
	writeNoUserInput(&b)
	writeGoal(&b, f.Goal)
	fmt.Fprintf(&b, "## Working directory\n\n%s\n\n", f.WorkDir)

	b.WriteString("## Your task\n\n")
	b.WriteString("The working directory may itself be a git repository, may contain nested git\n")
	b.WriteString("repositories (checkouts inside it, at any depth — two, three or more levels\n")
	b.WriteString("down), or both. Find every repository, not just the ones directly inside the\n")
	b.WriteString("working directory (for example with `find . -name .git -not -path '*/node_modules/*'`),\n")
	b.WriteString("and check each of them.\n\n")
	b.WriteString("In every repository, run `git status` and `git diff` to see what changed. Stage\n")
	b.WriteString("everything relevant to the goal above and commit it with a message that\n")
	b.WriteString("describes what changed and why, in your own words — do not just repeat the goal\n")
	b.WriteString("verbatim. Do not push, and do not create or switch branches.\n\n")
	b.WriteString("If a repository's working tree is already clean — nothing to commit — skip it;\n")
	b.WriteString("that is not an error. If every repository is clean, say so and stop.\n\n")
	if base := f.BaseHead; base != "" {
		b.WriteString("The work steps were told not to commit, but one may have anyway. A clean working\n")
		fmt.Fprintf(&b, "tree with commits already on top of %s in the working directory's own\n", base)
		b.WriteString("repository is therefore a normal outcome, not a problem: leave those commits as\n")
		b.WriteString("they are (do not amend, squash, reset or rewrite them), commit only what is\n")
		b.WriteString("still uncommitted, and list the existing commits in your report.\n\n")
	}

	b.WriteString("## When you are done\n\n")
	b.WriteString("Report each commit you made, naming its repository by its path relative to the\n")
	b.WriteString("working directory (not just the directory's name), or that there was nothing\n")
	b.WriteString("to commit.\n")

	return b.String()
}

// writeNoCommit is the work steps' no-commit rule, stated so that a goal text
// cannot override it: a goal that names a commit type or message (a Jira-style
// "fix: ..." line, say) was once read as an instruction to commit, which left
// the reviewer a clean tree and the commit task nothing to do.
func writeNoCommit(b *strings.Builder) {
	b.WriteString("## Do not commit\n\n")
	b.WriteString("Do NOT run `git commit`, whatever the goal says. A goal that mentions a commit\n")
	b.WriteString("type or message describes the commit the flow makes itself after review; it is\n")
	b.WriteString("not an instruction to you. Leave every change uncommitted in the working tree so\n")
	b.WriteString("the reviewer reads it as a diff, and do not amend, reset or stash.\n\n")
}

// writeNoUserInput reminds an agent that this run is unattended: nothing reads
// a question put to "the user", so asking one just stalls the step until it
// times out. Every prompt in this file carries it, right after the role
// framing, since that is where a model decides whether it is allowed to stop
// and ask.
func writeNoUserInput(b *strings.Builder) {
	b.WriteString("You are running unattended: no user is available to answer questions,\n")
	b.WriteString("clarify the goal, or approve actions. If something is ambiguous or\n")
	b.WriteString("underspecified, use your best judgment, make a reasonable assumption, and\n")
	b.WriteString("say what you assumed in your report — do not stop and wait for an answer.\n\n")
}

// writeGoal renders the flow's Goal verbatim under its own heading — verbatim
// because every fixer must see the same words the implementer did, and a
// paraphrase drifts a little further each round.
func writeGoal(b *strings.Builder, goal string) {
	b.WriteString("## Goal\n\n")
	b.WriteString(strings.TrimSpace(goal))
	b.WriteString("\n\n")
}

// writePlan renders the planner's output under its own heading, right after
// the goal — verbatim, the same reasoning writeGoal follows, so an
// implementer and every later fixer read the identical refinement. Omitted
// entirely when planning was not enabled or has not produced one yet.
func writePlan(b *strings.Builder, plan string) {
	if strings.TrimSpace(plan) == "" {
		return
	}
	b.WriteString("## Plan\n\n")
	b.WriteString(strings.TrimSpace(plan))
	b.WriteString("\n\n")
}

// findingLocation renders a finding's file:line, or a placeholder when the
// reviewer scoped it to the change rather than a place in it.
func findingLocation(f Finding) string {
	switch {
	case f.File != "" && f.Line > 0:
		return fmt.Sprintf("%s:%d", f.File, f.Line)
	case f.File != "":
		return f.File
	default:
		return "(no file)"
	}
}

// roundSummaryLine is one earlier round in one line: enough for the fixer to
// know what was already dealt with, not enough to re-litigate it.
func roundSummaryLine(r *Round) string {
	if r.Verdict == nil {
		return fmt.Sprintf("Round %d: %s, no verdict recorded", r.N, r.State)
	}
	n := len(r.Verdict.Findings)
	noun := "findings"
	if n == 1 {
		noun = "finding"
	}
	line := fmt.Sprintf("Round %d: %s, %d %s", r.N, r.Verdict.Decision, n, noun)
	if s := strings.TrimSpace(r.Verdict.Summary); s != "" {
		line += " — " + s
	}
	return line
}
