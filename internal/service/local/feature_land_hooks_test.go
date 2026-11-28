package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/featurerun"
)

func hookGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commitFiles writes files (path → body; an empty body removes it) and
// commits them.
func commitFiles(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for path, body := range files {
		full := filepath.Join(dir, path)
		if body == "" {
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hookGit(t, dir, "add", "-A")
	hookGit(t, dir, "commit", "-q", "-m", "c")
	return hookGit(t, dir, "rev-parse", "HEAD")
}

func TestOrderedPrefix(t *testing.T) {
	dir := t.TempDir()
	hookGit(t, dir, "init", "-q", "-b", "main")
	base := commitFiles(t, dir, map[string]string{"db/m/0009_a.sql": "a", "db/m/0010_b.sql": "b",
		"db/m/README.md": "r", "other/0001_x.sql": "x"})
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"above, with an up and a down file", map[string]string{"db/m/0011_c.up.sql": "u", "db/m/0011_c.down.sql": "d"}, nil},
		{"a long number is above", map[string]string{"db/m/20261127_d.sql": "d"}, nil},
		{"equal to the highest", map[string]string{"db/m/010_e.sql": "e"},
			[]string{"db/m/010_e.sql: its number 10 is not above 10", "(0010_b.sql)"}},
		{"below the highest", map[string]string{"db/m/0002_f.sql": "f"}, []string{"0002_f.sql: its number 2"}},
		{"two new entries with one number", map[string]string{"db/m/0012_g.sql": "g", "db/m/0012_h.sql": "h"},
			[]string{"another entry with number 12"}},
		{"names without a number and other dirs are not looked at",
			map[string]string{"db/m/notes.txt": "n", "other/0000_y.sql": "y"}, nil},
		{"a new directory entry counts", map[string]string{"db/m/0005_dir/up.sql": "u"}, []string{"0005_dir: its number 5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hookGit(t, dir, "checkout", "-q", "-B", "b", base)
			tip := commitFiles(t, dir, tc.files)
			got, err := orderedPrefix(ctx, dir, base, tip, "main", []string{"db/m/"})
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Join(got, "\n")
			if len(tc.want) == 0 && text != "" {
				t.Errorf("problems: %s", text)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("problems lack %q: %s", want, text)
				}
			}
		})
	}
	// A directory that the default branch does not have yet: any number.
	if got, err := orderedPrefix(ctx, dir, base, base, "main", []string{"new/dir"}); err != nil || len(got) != 0 {
		t.Errorf("new dir: %v %v", got, err)
	}
}

func TestPrefixOf(t *testing.T) {
	for name, want := range map[string]string{"0042_x.sql": "42", "000_x": "0", "7": "7", "x1": ""} {
		if got, _, _ := prefixOf(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if compareNumbers("100", "99") <= 0 || compareNumbers("42", "42") != 0 || compareNumbers("41", "42") >= 0 {
		t.Error("compareNumbers")
	}
}

// An error of a step after the merge does not say merge_failed.
func TestStepFailure(t *testing.T) {
	merged := &featurerun.Run{Land: &featurerun.Land{Repos: map[string]*featurerun.LandRepo{
		"api": {Update: featurerun.UpdateMerged, Merge: &featurerun.LandMerge{Merged: true}}}}}
	none := &featurerun.Run{Land: &featurerun.Land{Repos: map[string]*featurerun.LandRepo{
		"api": {Update: featurerun.UpdateMerged}}}}
	err := errors.New("bd list: exit 1")
	for _, tc := range []struct {
		run   *featurerun.Run
		phase string
		want  featurerun.LandOutcome
	}{
		{merged, featurerun.LandPhaseClose, featurerun.LandCloseFailed},
		{merged, featurerun.LandPhaseCleanup, featurerun.LandCloseFailed},
		{merged, featurerun.LandPhasePush, featurerun.LandPushFailed},
		{merged, featurerun.LandPhaseMerge, featurerun.LandPartial},
		{none, featurerun.LandPhaseMerge, featurerun.LandMergeFailed},
		{none, featurerun.LandPhaseUpdate, featurerun.LandMergeFailed},
		{none, featurerun.LandPhaseHooks, featurerun.LandHookFailed},
		{none, featurerun.LandPhaseCheck, featurerun.LandCheckFailed},
	} {
		got, reason := stepFailure(tc.run, tc.phase, err)
		if got != tc.want || !strings.Contains(reason, "bd list: exit 1") {
			t.Errorf("%s: %s (%s), want %s", tc.phase, got, reason, tc.want)
		}
	}
}

// The goal of an update flow quotes a failed hook.
func TestLastLandQuotesHooks(t *testing.T) {
	run := &featurerun.Run{State: featurerun.StateLandFailed, Land: &featurerun.Land{
		Outcome: featurerun.LandHookFailed, Error: "the pre-land hook(s) order in api failed",
		Repos: map[string]*featurerun.LandRepo{"api": {Hooks: []featurerun.LandHookResult{
			{Name: "env", Kind: "run"},
			{Name: "order", Kind: "ordered_prefix", Exit: 1, Output: "db/m/0003_x.sql: its number 3 is not above 3"}}}}}}
	got := lastLand(run)
	for _, want := range []string{"It ended hook_failed", "The pre-land hook order (ordered_prefix) failed in api (exit 1)",
		"db/m/0003_x.sql: its number 3 is not above 3"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hook env") {
		t.Errorf("quotes a hook that passed:\n%s", got)
	}
}
