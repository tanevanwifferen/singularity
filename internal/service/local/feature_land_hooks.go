package local

// The pre-land hooks of a land (plan section 3.6 step 4, section 6c): after
// the update, on the updated branch, in each repo that lands. They only
// detect (open question 5): a hook that fails stops the land with its
// output, and an update flow, which a reviewer reviews, does the fix.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
	"gitlab.com/tanevanwifferen1/singularity/internal/git"
	"gitlab.com/tanevanwifferen1/singularity/internal/project"
)

// hookKind is "run" or the name of the builtin.
func hookKind(h project.LandHook) string {
	if h.Builtin != "" {
		return h.Builtin
	}
	return "run"
}

// hooksFor are the hooks that run in repo name.
func hooksFor(hooks []project.LandHook, name string) []project.LandHook {
	var out []project.LandHook
	for _, h := range hooks {
		if len(h.Repos) == 0 || slices.Contains(h.Repos, name) {
			out = append(out, h)
		}
	}
	return out
}

// landHooks is step 4. It first records the tip of the branch that the
// hooks and the check run on (the merge lands that commit or nothing).
// Every hook runs, also after one failed, so that the update flow sees
// every problem at once.
func (s *localFeatureService) landHooks(ctx context.Context, id string, cfg project.FeatureRunsConfig) error {
	if err := s.recordChecked(id); err != nil {
		return err
	}
	hooks := cfg.Hooks()
	if len(hooks) == 0 {
		return nil
	}
	run, _ := s.runs.Get(id)
	timeout := time.Duration(cfg.CheckTimeout()) * time.Second
	release := s.exclusive(run.Project, cfg.Runtime.HasExclusive(project.StepHooks))
	results := map[string][]featurerun.LandHookResult{}
	var failed, changed, moved []string
	for _, name := range slices.Sorted(maps.Keys(run.Land.Repos)) {
		lr := run.Land.Repos[name]
		if !lr.Lands() || lr.Merge != nil && lr.Merge.Merged {
			continue
		}
		for _, h := range hooksFor(hooks, name) {
			res, stopped := s.runHook(ctx, run, name, lr, h, timeout)
			if stopped {
				release()
				return errDaemonStopping
			}
			results[name] = append(results[name], res)
			if res.Failed() {
				failed = append(failed, fmt.Sprintf("%s in %s", h.Name, name))
			}
			if len(res.Changed) > 0 {
				changed = append(changed, fmt.Sprintf("%s in %s", h.Name, name))
			}
			if len(res.Moved) > 0 {
				moved = append(moved, fmt.Sprintf("%s in %s", h.Name, name))
			}
		}
	}
	release()
	if err := s.saveLand(id, func(run *featurerun.Run) {
		for name, r := range results {
			run.Land.Repos[name].Hooks = r
		}
	}); err != nil {
		return err
	}
	if len(failed) == 0 {
		return nil
	}
	run, _ = s.runs.Get(id)
	reason := fmt.Sprintf("the pre-land hook(s) %s failed on the updated branch; nothing was merged%s. A hook "+
		"only detects: fix it with `singl feature flow --run %s --update` (its goal has the hooks' output), then "+
		"land again", strings.Join(failed, ", "), mergedBefore(run), run.ID)
	if len(changed) > 0 {
		reason += fmt.Sprintf(". The hook(s) %s changed files in the worktree, which a hook must not do (each "+
			"hook's output lists them); the changes are left there uncommitted, and a land refuses while they are "+
			"there: the update flow commits what is right, or remove them", strings.Join(changed, ", "))
	}
	if len(moved) > 0 {
		reason += fmt.Sprintf(". The hook(s) %s moved HEAD in a worktree of the run (a commit, a reset or a "+
			"checkout), which a hook must not do (each hook's output says where). Nothing was taken off: a land "+
			"refuses to merge a commit that a hook made while the branch has it, because no review saw it. Take "+
			"those commits off the branch BEFORE any update flow (`singl feature land --run %s --dry-run` names "+
			"them and the reset): an update flow commits on top of them, and a reset then takes its work off too",
			strings.Join(moved, ", "), run.ID)
	}
	return s.stopLand(id, featurerun.LandHookFailed, reason)
}

// plannedHooks are the hooks a land would run in each repo, for a dry run.
func plannedHooks(cfg project.FeatureRunsConfig, repos map[string]*featurerun.LandRepo) {
	for name, lr := range repos {
		if !lr.Lands() {
			continue
		}
		for _, h := range hooksFor(cfg.Hooks(), name) {
			lr.Hooks = append(lr.Hooks, featurerun.LandHookResult{Name: h.Name, Kind: hookKind(h), Planned: true})
		}
	}
}

// runHook runs one hook in one repo. stopped says that the daemon stops
// and killed it: the result is not to be written.
func (s *localFeatureService) runHook(ctx context.Context, run *featurerun.Run, name string, lr *featurerun.LandRepo,
	h project.LandHook, timeout time.Duration) (_ featurerun.LandHookResult, stopped bool) {
	out := featurerun.LandHookResult{Name: h.Name, Kind: hookKind(h)}
	repo := run.Repos[name]
	fail := func(err error) (featurerun.LandHookResult, bool) {
		out.Exit, out.Output = 2, err.Error()
		return out, false
	}
	if h.Builtin == project.HookOrderedPrefix {
		started := time.Now()
		problems, err := orderedPrefix(ctx, repo.Path, lr.DefaultAtUpdate, lr.Checked, repo.DefaultBranch, h.Dirs)
		out.DurationSecs = time.Since(started).Round(10 * time.Millisecond).Seconds()
		if err != nil {
			return fail(err)
		}
		if len(problems) > 0 {
			out.Exit, out.Output = 1, tail(strings.Join(problems, "\n"))
		}
		return out, false
	}
	env, cleanup, err := hookEnv(ctx, run, name, lr)
	if err != nil {
		return fail(err)
	}
	defer cleanup()
	if _, err := os.Stat(repo.Worktree); err != nil {
		return fail(fmt.Errorf("the worktree %s is not there, so the hook did not run", repo.Worktree))
	}
	before, err := runStatus(ctx, run)
	if err != nil {
		return fail(err)
	}
	headsBefore, err := runHeads(ctx, run)
	if err != nil {
		return fail(err)
	}
	res := s.shells.run(ctx, repo.Worktree, h.Run, env, timeout)
	if res.Stopped {
		return out, true
	}
	out.Exit, out.TimedOut, out.DurationSecs, out.Output = res.Exit, res.TimedOut, res.DurationSecs, res.Output
	out.Moved = headMoves(ctx, run, headsBefore)
	if len(out.Moved) > 0 {
		out.Output = tail(strings.TrimSpace(out.Output + "\n\nThe hook moved HEAD, which a hook must not do (it " +
			"only detects); a land refuses to merge the commits it made while the branch has them:\n" +
			movesText(out.Moved)))
	}
	after, err := runStatus(ctx, run)
	if err != nil {
		// Fail closed: what the hook did to the worktrees is not known.
		after = map[string][]string{name: {"?? (the status after the hook could not be read: " + err.Error() + ")"}}
	}
	out.Changed = statusChanges(before, after, name)
	if len(out.Changed) > 0 {
		shown := out.Changed
		if len(shown) > maxChangedShown {
			shown = append(slices.Clone(shown[:maxChangedShown]), fmt.Sprintf("... and %d more",
				len(out.Changed)-maxChangedShown))
			out.Changed = shown
		}
		out.Output = tail(strings.TrimSpace(out.Output + "\n\nThe hook changed the worktree, which a hook must " +
			"not do (it only detects); the changes are left uncommitted:\n" + strings.Join(shown, "\n")))
	}
	return out, false
}

// maxChangedShown is how many changed paths, or commits of a HEAD move, a
// hook result keeps.
const maxChangedShown = 50

// runStatus is, per repo of the run, what git status --porcelain shows in
// its worktree: untracked files one by one, ignored files not, the
// worktrees of other repos nested in it left out. A land starts only with
// clean worktrees (landRefusal), so before the hooks it is empty.
func runStatus(ctx context.Context, run *featurerun.Run) (map[string][]string, error) {
	out := map[string][]string{}
	all := worktrees(run)
	for name, dir := range all {
		args := []string{"-C", dir, "status", "--porcelain", "-z", "--untracked-files=all", "--", "."}
		for _, other := range all {
			if rel, err := filepath.Rel(dir, other); err == nil && other != dir && featurerun.Within(other, dir) {
				args = append(args, ":(exclude)"+rel)
			}
		}
		raw, err := exec.CommandContext(ctx, "git", args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git status in the worktree of %s (%s): %w", name, dir, err)
		}
		fields := strings.Split(string(raw), "\x00")
		for i := 0; i < len(fields); i++ {
			entry := fields[i]
			if len(entry) < 4 {
				continue
			}
			// A rename or a copy is followed by the path it came from.
			if strings.ContainsAny(entry[:2], "RC") && i+1 < len(fields) {
				entry += " <- " + fields[i+1]
				i++
			}
			out[name] = append(out[name], entry)
		}
	}
	return out, nil
}

// statusChanges are the entries that differ between two runStatus of a
// hook that ran in repo own; those of another repo name it.
func statusChanges(before, after map[string][]string, own string) []string {
	var out []string
	names := slices.Sorted(maps.Keys(after))
	for name := range before {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		suffix := ""
		if name != own {
			suffix = " (in the worktree of " + name + ")"
		}
		for _, e := range after[name] {
			if !slices.Contains(before[name], e) {
				out = append(out, e+suffix)
			}
		}
		for _, e := range before[name] {
			if !slices.Contains(after[name], e) {
				out = append(out, e+suffix+" (changed back or gone)")
			}
		}
	}
	return out
}

// hookEnv is the environment of a `run` hook: the run's, and what plan
// section 6c names. SINGL_ADDED_FILES is a file that lists, one per line,
// the paths that the branch adds to the default branch it was updated
// with; cleanup removes it.
func hookEnv(ctx context.Context, run *featurerun.Run, name string, lr *featurerun.LandRepo) ([]string,
	func(), error) {
	repo := run.Repos[name]
	added, err := git.AddedFiles(ctx, repo.Path, lr.DefaultAtUpdate, lr.Checked)
	if err != nil {
		return nil, nil, err
	}
	feature := lr.FeatureAtUpdate
	if feature == "" {
		feature = lr.Checked
	}
	base, err := git.MergeBase(ctx, repo.Path, feature, lr.DefaultAtUpdate)
	if err != nil {
		return nil, nil, err
	}
	file, err := os.CreateTemp("", "singl-added-*.txt")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.Remove(file.Name()) }
	text := strings.Join(added, "\n")
	if text != "" {
		text += "\n"
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		cleanup()
		return nil, nil, err
	}
	if err := file.Close(); err != nil {
		cleanup()
		return nil, nil, err
	}
	env := append(run.Env(), "SINGL_REPO="+name, "SINGL_DEFAULT_BRANCH="+repo.DefaultBranch,
		"SINGL_BASE_COMMIT="+lr.DefaultAtUpdate, "SINGL_MERGE_BASE="+base, "SINGL_FEATURE_BRANCH="+run.Branch,
		"SINGL_FEATURE_COMMIT="+lr.Checked, "SINGL_ADDED_FILES="+file.Name())
	return env, cleanup, nil
}

// prefixOf is the numeric prefix of a name without its leading zeros ("0"
// for zeros only), and the name up to its first dot; ok is false when the
// name does not start with a digit.
func prefixOf(name string) (number, stem string, ok bool) {
	n := 0
	for n < len(name) && name[n] >= '0' && name[n] <= '9' {
		n++
	}
	if n == 0 {
		return "", "", false
	}
	number = strings.TrimLeft(name[:n], "0")
	if number == "" {
		number = "0"
	}
	stem, _, _ = strings.Cut(name, ".")
	return number, stem, true
}

// compareNumbers compares two numbers without leading zeros, of any length.
func compareNumbers(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// orderedPrefix is the builtin hook ordered_prefix: every entry that the
// branch (at tip) adds to one of dirs, compared with the default branch it
// was updated with (base), must have a numeric prefix above every prefix in
// that directory on base, and no other new entry may have the same number
// unless it has the same name up to the first dot (0044_x.up.sql and
// 0044_x.down.sql). Names that do not start with a digit are not looked
// at. It answers the problems found.
func orderedPrefix(ctx context.Context, repo, base, tip, defaultBranch string, dirs []string) ([]string, error) {
	var problems []string
	for _, dir := range dirs {
		dir = strings.TrimSuffix(dir, "/")
		before, err := git.TreeEntries(ctx, repo, base, dir)
		if err != nil {
			return nil, err
		}
		after, err := git.TreeEntries(ctx, repo, tip, dir)
		if err != nil {
			return nil, err
		}
		highest, highestName := "", ""
		for _, name := range before {
			if number, _, ok := prefixOf(name); ok && (highest == "" || compareNumbers(number, highest) > 0) {
				highest, highestName = number, name
			}
		}
		stems := map[string]string{}
		for _, name := range after {
			number, stem, ok := prefixOf(name)
			if !ok || slices.Contains(before, name) {
				continue
			}
			if highest != "" && compareNumbers(number, highest) <= 0 {
				problems = append(problems, fmt.Sprintf("%s/%s: its number %s is not above %s, the highest in %s "+
					"on %s (%s); renumber it after %s", dir, name, number, highest, dir, defaultBranch, highestName,
					highestName))
			}
			if other, seen := stems[number]; seen && other != stem {
				problems = append(problems, fmt.Sprintf("%s/%s: the branch adds another entry with number %s "+
					"(%s); each new number must be unique", dir, name, number, other))
			} else if !seen {
				stems[number] = stem
			}
		}
	}
	return problems, nil
}
