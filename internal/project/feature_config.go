package project

// The feature_runs block of a project in projects.json (plan section 5.1).
// Feature runs read it from there only (open question 6).

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// The merge styles of a land (open question 3).
const (
	// MergeStyleMerge is a real --no-ff merge commit: one feature, one
	// merge to revert. It is the default.
	MergeStyleMerge = "merge"
	// MergeStyleSquash is one commit with the feature's changes.
	MergeStyleSquash = "squash"
	// MergeStyleFF moves the default branch to the feature's tip.
	MergeStyleFF = "ff"
)

// DefaultBranchTemplate is the branch name of a run when the project sets
// none.
const DefaultBranchTemplate = "feat/{target}-{slug}"

// DefaultCheckTimeoutSecs bounds the check command when the project sets no
// check_timeout_secs.
const DefaultCheckTimeoutSecs = 1800

// FeatureRunsConfig is the feature_runs block. Every key is optional.
type FeatureRunsConfig struct {
	BranchTemplate   string      `json:"branch_template,omitempty"`
	Check            string      `json:"check,omitempty"`
	CheckTimeoutSecs int         `json:"check_timeout_secs,omitempty"`
	Land             *LandConfig `json:"land,omitempty"`
	HouseRules       string      `json:"house_rules,omitempty"`
	HouseRulesFile   string      `json:"house_rules_file,omitempty"`
	MergeRules       string      `json:"merge_rules,omitempty"`
	// Not read by this version (plan sections 5.1 and 5.3); kept so that a
	// rewrite of projects.json does not drop them.
	FlowDefaults json.RawMessage `json:"flow_defaults,omitempty"`
	Runtime      json.RawMessage `json:"runtime,omitempty"`
}

// LandConfig is the land block of feature_runs.
type LandConfig struct {
	// Base is where a land takes the default branch from. Only "local", the
	// local default branch, is known (open question 2).
	Base           string `json:"base,omitempty"`
	MergeStyle     string `json:"merge_style,omitempty"`
	AllowSkipCheck bool   `json:"allow_skip_check,omitempty"`
	// Not done by this version: a land never pushes and never starts by
	// itself, and runs no hooks and no after-land command.
	Push      bool            `json:"push,omitempty"`
	Auto      bool            `json:"auto,omitempty"`
	AfterLand string          `json:"after_land,omitempty"`
	Hooks     json.RawMessage `json:"hooks,omitempty"`
}

// MergeStyle is the configured merge style, or the default.
func (c *FeatureRunsConfig) MergeStyle() string {
	if c != nil && c.Land != nil && c.Land.MergeStyle != "" {
		return c.Land.MergeStyle
	}
	return MergeStyleMerge
}

// AllowSkipCheck reports whether `feature land --no-check` is allowed.
func (c *FeatureRunsConfig) AllowSkipCheck() bool {
	return c != nil && c.Land != nil && c.Land.AllowSkipCheck
}

// CheckTimeout is the bound of the check command in seconds.
func (c *FeatureRunsConfig) CheckTimeout() int {
	if c != nil && c.CheckTimeoutSecs > 0 {
		return c.CheckTimeoutSecs
	}
	return DefaultCheckTimeoutSecs
}

// Unsupported names the keys that are set but that this version does not
// act on, so that a land can say so.
func (c *FeatureRunsConfig) Unsupported() []string {
	if c == nil {
		return nil
	}
	var out []string
	set := func(raw json.RawMessage) bool {
		s := strings.TrimSpace(string(raw))
		return s != "" && s != "null" && s != "[]" && s != "{}"
	}
	if c.Land != nil {
		if c.Land.Push {
			out = append(out, "land.push (nothing is pushed)")
		}
		if c.Land.Auto {
			out = append(out, "land.auto (a land starts only by `feature land`)")
		}
		if c.Land.AfterLand != "" {
			out = append(out, "land.after_land (not run)")
		}
		if set(c.Land.Hooks) {
			out = append(out, "land.hooks (not run)")
		}
	}
	if set(c.Runtime) {
		out = append(out, "runtime (no slots and no env)")
	}
	if set(c.FlowDefaults) {
		out = append(out, "flow_defaults (not applied)")
	}
	return out
}

var placeholder = regexp.MustCompile(`\{[^{}]*\}`)

// Validate checks the values a feature run acts on.
func (c *FeatureRunsConfig) Validate() error {
	if c == nil {
		return nil
	}
	if c.CheckTimeoutSecs < 0 {
		return fmt.Errorf("check_timeout_secs must not be negative")
	}
	if c.Land != nil {
		switch c.Land.MergeStyle {
		case "", MergeStyleMerge, MergeStyleSquash, MergeStyleFF:
		default:
			return fmt.Errorf("land.merge_style %q is not %s, %s or %s", c.Land.MergeStyle,
				MergeStyleMerge, MergeStyleSquash, MergeStyleFF)
		}
		if c.Land.Base != "" && c.Land.Base != BaseLocal {
			return fmt.Errorf("land.base %q is not supported: a land goes into the local default branch (%q)",
				c.Land.Base, BaseLocal)
		}
	}
	for _, p := range placeholder.FindAllString(c.BranchTemplate, -1) {
		if p != "{target}" && p != "{slug}" {
			return fmt.Errorf("branch_template has the unknown placeholder %s (known: {target}, {slug})", p)
		}
	}
	return nil
}

// FeatureRuns is the feature_runs block of the project key, as projects.json
// has it now: an edit made since the daemon started counts. A project
// without the block has the zero config.
func (l *Loader) FeatureRuns(key string) (FeatureRunsConfig, error) {
	if err := l.reloadIfChanged(); err != nil {
		return FeatureRunsConfig{}, fmt.Errorf("projects.json: %w", err)
	}
	l.mu.RLock()
	def, ok := l.config.Projects[key]
	l.mu.RUnlock()
	if !ok {
		return FeatureRunsConfig{}, fmt.Errorf("project %q not found in config", key)
	}
	if def.FeatureRuns == nil {
		return FeatureRunsConfig{}, nil
	}
	cfg := *def.FeatureRuns
	if cfg.Land != nil {
		land := *cfg.Land
		cfg.Land = &land
	}
	if err := cfg.Validate(); err != nil {
		return FeatureRunsConfig{}, fmt.Errorf("projects.json, project %s, feature_runs: %w", key, err)
	}
	return cfg, nil
}
