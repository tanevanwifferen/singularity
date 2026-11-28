package project

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFeatureRunsConfigValidate(t *testing.T) {
	for _, tc := range []struct {
		cfg  FeatureRunsConfig
		want string
	}{
		{FeatureRunsConfig{}, ""},
		{FeatureRunsConfig{BranchTemplate: "feat/{target}-{slug}", Land: &LandConfig{MergeStyle: "squash", Base: "local"}}, ""},
		{FeatureRunsConfig{Land: &LandConfig{MergeStyle: "rebase"}}, `merge_style "rebase"`},
		{FeatureRunsConfig{Land: &LandConfig{Base: "origin"}}, `land.base "origin"`},
		{FeatureRunsConfig{BranchTemplate: "feat/{run}"}, "unknown placeholder {run}"},
		{FeatureRunsConfig{CheckTimeoutSecs: -1}, "negative"},
	} {
		err := tc.cfg.Validate()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v, want %q", tc.cfg, err, tc.want)
		}
	}
}

// The keys survive a rewrite of projects.json; only after_land and
// flow_defaults are not done, and a land says so.
func TestFeatureRunsConfigKeepsKeys(t *testing.T) {
	raw := `{"check":"make check","land":{"merge_style":"ff","push":true,"auto":true,"after_land":"deploy",` +
		`"hooks":[{"name":"x","run":"y"}]},"runtime":{"slots":3},"flow_defaults":{"max_rounds":2}}`
	var cfg FeatureRunsConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"hooks":[{"name":"x","run":"y"}]`, `"runtime":{"slots":3}`, `"push":true`,
		`"auto":true`, `"flow_defaults":{"max_rounds":2}`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%s lacks %s", out, want)
		}
	}
	if got := strings.Join(cfg.Unsupported(), "; "); got != "land.after_land (not run); flow_defaults (not applied)" {
		t.Errorf("unsupported = %s", got)
	}
	if !cfg.Push() || !cfg.AutoLand() || len(cfg.Hooks()) != 1 || (&FeatureRunsConfig{}).Push() {
		t.Error("push, auto or hooks")
	}
	if cfg.MergeStyle() != MergeStyleFF || (&FeatureRunsConfig{}).MergeStyle() != MergeStyleMerge ||
		cfg.CheckTimeout() != DefaultCheckTimeoutSecs {
		t.Error("defaults")
	}
}

func TestFeatureRunsConfigValidateRuntimeAndHooks(t *testing.T) {
	hook := func(h LandHook) FeatureRunsConfig { return FeatureRunsConfig{Land: &LandConfig{Hooks: []LandHook{h}}} }
	rt := func(r RuntimeConfig) FeatureRunsConfig { return FeatureRunsConfig{Runtime: &r} }
	for _, tc := range []struct {
		cfg  FeatureRunsConfig
		want string
	}{
		{hook(LandHook{Name: "m", Builtin: HookOrderedPrefix, Dirs: []string{"db/migrations"}}), ""},
		{hook(LandHook{Name: "s", Run: "scripts/x.sh", Repos: []string{"api"}}), ""},
		{hook(LandHook{Run: "x"}), "has no name"},
		{hook(LandHook{Name: "a"}), "needs one of run and builtin"},
		{hook(LandHook{Name: "a", Run: "x", Builtin: HookOrderedPrefix}), "needs one of run and builtin"},
		{hook(LandHook{Name: "a", Builtin: "renumber"}), `unknown builtin "renumber"`},
		{hook(LandHook{Name: "a", Builtin: HookOrderedPrefix}), "needs dirs"},
		{hook(LandHook{Name: "a", Run: "x", Dirs: []string{"d"}}), "dirs is only for"},
		{hook(LandHook{Name: "a", Builtin: HookOrderedPrefix, Dirs: []string{"../up"}}), "inside the repo"},
		{hook(LandHook{Name: "a", Builtin: HookOrderedPrefix, Dirs: []string{"/abs"}}), "inside the repo"},
		{FeatureRunsConfig{Land: &LandConfig{Hooks: []LandHook{{Name: "a", Run: "x"}, {Name: "a", Run: "y"}}}},
			"used twice"},
		{rt(RuntimeConfig{Slots: 2, PortBase: 18100, PortStep: 10, Exclusive: []string{"check", "setup"},
			Env: map[string]string{"PORT": "{port}", "DB": "px_{slot}_{run}_{branch_slug}"}}), ""},
		{rt(RuntimeConfig{Env: map[string]string{"X": "{run}"}}), ""},
		{rt(RuntimeConfig{Slots: -1}), "slots must not be negative"},
		{rt(RuntimeConfig{Env: map[string]string{"X": "{slot}"}}), "needs runtime.slots"},
		{rt(RuntimeConfig{Slots: 1, Env: map[string]string{"X": "{port}"}}), "needs runtime.port_base"},
		{rt(RuntimeConfig{Env: map[string]string{"X": "{target}"}}), "unknown placeholder {target}"},
		{rt(RuntimeConfig{Env: map[string]string{"1X": "a"}}), "not a variable name"},
		{rt(RuntimeConfig{Env: map[string]string{"BEADS_DIR": "/tmp/other"}}), "BEADS_DIR is reserved"},
		{rt(RuntimeConfig{Env: map[string]string{"SINGL_RUN": "fr9"}}), "SINGL_RUN is reserved"},
		{rt(RuntimeConfig{Env: map[string]string{"SINGLE": "ok", "PATH_EXTRA": "ok"}}), ""},
		{rt(RuntimeConfig{Exclusive: []string{"merge"}}), `"merge" is not one of`},
	} {
		err := tc.cfg.Validate()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v, want %q", tc.cfg, err, tc.want)
		}
	}
	if err := validateHookRepos([]LandHook{{Name: "a", Run: "x", Repos: []string{"web"}}}, []string{"api"}); err == nil ||
		!strings.Contains(err.Error(), `no repo "web"`) {
		t.Errorf("unknown repo: %v", err)
	}
}

func TestRuntimeExpandEnv(t *testing.T) {
	r := &RuntimeConfig{Slots: 3, PortBase: 18100, PortStep: 10,
		Env: map[string]string{"API_PORT": "{port}", "DB": "px_{slot}", "NAME": "{run}-{branch_slug}"}}
	slot := 2
	got := r.ExpandEnv(&slot, "fr4", "feat/px-1 Export")
	if got["API_PORT"] != "18120" || got["DB"] != "px_2" || !strings.HasPrefix(got["NAME"], "fr4-feat") {
		t.Errorf("env = %v", got)
	}
	if (&RuntimeConfig{PortBase: 5}).Port(3) != 8 {
		t.Error("the port step defaults to 1")
	}
	r.Exclusive = []string{StepCheck}
	if !r.HasExclusive(StepCheck) || r.HasExclusive(StepSetup) || (*RuntimeConfig)(nil).HasExclusive(StepCheck) {
		t.Error("exclusive")
	}
}
