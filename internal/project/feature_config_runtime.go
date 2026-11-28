package project

// The runtime block (plan section 5.3) and the pre-land hooks (section 6c)
// of the feature_runs config.

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// RuntimeConfig is the runtime resources of a project's feature runs: slots
// that limit the active runs, an environment per run, and commands that
// make and remove what a run needs.
type RuntimeConfig struct {
	// Slots is the number of runs that may be active at once; 0 means no
	// limit and no slot.
	Slots int `json:"slots,omitempty"`
	// Env is given to the agents of a run's flows, to setup, teardown, the
	// hooks and the check. Values may hold {slot}, {port}, {run} and
	// {branch_slug}.
	Env map[string]string `json:"env,omitempty"`
	// {port} is PortBase + slot*PortStep; PortStep defaults to 1.
	PortBase int `json:"port_base,omitempty"`
	PortStep int `json:"port_step,omitempty"`
	// Setup runs once when a run starts, Teardown once when it ends, both
	// with sh in the run's workflow dir.
	Setup    string `json:"setup,omitempty"`
	Teardown string `json:"teardown,omitempty"`
	// Exclusive names the steps that run one at a time in the project: of
	// all runs, at most one of these steps runs at once.
	Exclusive []string `json:"exclusive,omitempty"`
}

// The steps that Exclusive can name.
const (
	StepSetup    = "setup"
	StepHooks    = "hooks"
	StepCheck    = "check"
	StepTeardown = "teardown"
)

var exclusiveSteps = []string{StepSetup, StepHooks, StepCheck, StepTeardown}

// The builtin hooks.
const (
	// HookOrderedPrefix checks that every entry a branch adds to a
	// directory has a numeric prefix above all those on the default branch.
	HookOrderedPrefix = "ordered_prefix"
)

// LandHook is one pre-land hook. It runs in each repo that lands (or those
// of Repos), in the repo's worktree, after the update. It only detects: a
// hook never changes what is merged.
type LandHook struct {
	Name string `json:"name"`
	// Run is a command for sh; Builtin names a builtin hook. One of the two.
	Run     string `json:"run,omitempty"`
	Builtin string `json:"builtin,omitempty"`
	// Dirs are the directories of ordered_prefix, relative to the repo.
	Dirs []string `json:"dirs,omitempty"`
	// Repos limits the hook to these repos (by name); empty means all.
	Repos []string `json:"repos,omitempty"`
}

// HasExclusive reports whether step runs one at a time in the project.
func (r *RuntimeConfig) HasExclusive(step string) bool {
	return r != nil && slices.Contains(r.Exclusive, step)
}

var (
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	envKnown    = []string{"{slot}", "{port}", "{run}", "{branch_slug}"}
	slotHolders = []string{"{slot}", "{port}"}
)

func (r *RuntimeConfig) validate() error {
	if r == nil {
		return nil
	}
	switch {
	case r.Slots < 0:
		return fmt.Errorf("runtime.slots must not be negative")
	case r.PortBase < 0 || r.PortStep < 0:
		return fmt.Errorf("runtime.port_base and runtime.port_step must not be negative")
	}
	for _, name := range slices.Sorted(maps.Keys(r.Env)) {
		if !envName.MatchString(name) {
			return fmt.Errorf("runtime.env: %q is not a variable name", name)
		}
		// singularity sets these for the run's agents and commands; a project
		// must not point them elsewhere (another beads database, another run).
		if name == "BEADS_DIR" || strings.HasPrefix(name, "SINGL_") {
			return fmt.Errorf("runtime.env: %s is reserved (BEADS_DIR and SINGL_* are set by singularity)", name)
		}
		for _, p := range placeholder.FindAllString(r.Env[name], -1) {
			switch {
			case !slices.Contains(envKnown, p):
				return fmt.Errorf("runtime.env.%s has the unknown placeholder %s (known: %s)", name, p,
					strings.Join(envKnown, ", "))
			case slices.Contains(slotHolders, p) && r.Slots == 0:
				return fmt.Errorf("runtime.env.%s uses %s, which needs runtime.slots", name, p)
			case p == "{port}" && r.PortBase == 0:
				return fmt.Errorf("runtime.env.%s uses {port}, which needs runtime.port_base", name)
			}
		}
	}
	for _, step := range r.Exclusive {
		if !slices.Contains(exclusiveSteps, step) {
			return fmt.Errorf("runtime.exclusive: %q is not one of %s", step, strings.Join(exclusiveSteps, ", "))
		}
	}
	return nil
}

// Port is the port of a slot.
func (r *RuntimeConfig) Port(slot int) int {
	step := r.PortStep
	if step == 0 {
		step = 1
	}
	return r.PortBase + slot*step
}

// ExpandEnv fills in the placeholders of Env for one run. slot is nil for a
// project without slots.
func (r *RuntimeConfig) ExpandEnv(slot *int, run, branch string) map[string]string {
	if r == nil || len(r.Env) == 0 {
		return nil
	}
	pairs := []string{"{run}", run, "{branch_slug}", SlugifyForPath(branch)}
	if slot != nil {
		pairs = append(pairs, "{slot}", strconv.Itoa(*slot), "{port}", strconv.Itoa(r.Port(*slot)))
	}
	replace := strings.NewReplacer(pairs...)
	out := make(map[string]string, len(r.Env))
	for name, value := range r.Env {
		out[name] = replace.Replace(value)
	}
	return out
}

func validateHooks(hooks []LandHook) error {
	seen := map[string]bool{}
	for i, h := range hooks {
		where := fmt.Sprintf("land.hooks[%d]", i)
		switch {
		case strings.TrimSpace(h.Name) == "":
			return fmt.Errorf("%s has no name", where)
		case seen[h.Name]:
			return fmt.Errorf("%s: the name %q is used twice", where, h.Name)
		case (strings.TrimSpace(h.Run) == "") == (h.Builtin == ""):
			return fmt.Errorf("%s (%s) needs one of run and builtin", where, h.Name)
		case h.Builtin != "" && h.Builtin != HookOrderedPrefix:
			return fmt.Errorf("%s (%s): unknown builtin %q (known: %s)", where, h.Name, h.Builtin, HookOrderedPrefix)
		case h.Builtin == HookOrderedPrefix && len(h.Dirs) == 0:
			return fmt.Errorf("%s (%s): %s needs dirs", where, h.Name, HookOrderedPrefix)
		case h.Builtin == "" && len(h.Dirs) > 0:
			return fmt.Errorf("%s (%s): dirs is only for builtin %s", where, h.Name, HookOrderedPrefix)
		}
		seen[h.Name] = true
		for _, dir := range h.Dirs {
			clean := path.Clean(dir)
			if dir == "" || path.IsAbs(dir) || clean == ".." || strings.HasPrefix(clean, "../") {
				return fmt.Errorf("%s (%s): dir %q must be a path inside the repo, relative to its root", where,
					h.Name, dir)
			}
		}
	}
	return nil
}

// validateHookRepos refuses a hook that names a repo the project lacks.
func validateHookRepos(hooks []LandHook, repos []string) error {
	for _, h := range hooks {
		for _, name := range h.Repos {
			if !slices.Contains(repos, name) {
				return fmt.Errorf("land.hooks (%s): the project has no repo %q (it has %s)", h.Name, name,
					strings.Join(repos, ", "))
			}
		}
	}
	return nil
}

// clone is a copy that shares nothing a caller could change.
func (c *FeatureRunsConfig) clone() FeatureRunsConfig {
	out := *c
	if c.Land != nil {
		land := *c.Land
		land.Hooks = slices.Clone(land.Hooks)
		for i := range land.Hooks {
			land.Hooks[i].Dirs = slices.Clone(land.Hooks[i].Dirs)
			land.Hooks[i].Repos = slices.Clone(land.Hooks[i].Repos)
		}
		out.Land = &land
	}
	if c.Runtime != nil {
		rt := *c.Runtime
		rt.Env = maps.Clone(rt.Env)
		rt.Exclusive = slices.Clone(rt.Exclusive)
		out.Runtime = &rt
	}
	return out
}
