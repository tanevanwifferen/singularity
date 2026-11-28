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

// The keys of later versions survive a rewrite of projects.json, and a land
// says that it does not act on them.
func TestFeatureRunsConfigKeepsLaterKeys(t *testing.T) {
	raw := `{"check":"make check","land":{"merge_style":"ff","push":true,"hooks":[{"name":"x","run":"y"}]},` +
		`"runtime":{"slots":3}}`
	var cfg FeatureRunsConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"hooks":[{"name":"x","run":"y"}]`, `"runtime":{"slots":3}`, `"push":true`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%s lacks %s", out, want)
		}
	}
	got := strings.Join(cfg.Unsupported(), "; ")
	for _, want := range []string{"land.push", "land.hooks", "runtime"} {
		if !strings.Contains(got, want) {
			t.Errorf("unsupported = %s, lacks %s", got, want)
		}
	}
	if cfg.MergeStyle() != MergeStyleFF || (&FeatureRunsConfig{}).MergeStyle() != MergeStyleMerge ||
		cfg.CheckTimeout() != DefaultCheckTimeoutSecs {
		t.Error("defaults")
	}
}
