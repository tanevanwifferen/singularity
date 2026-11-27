package beads

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// LookPathFunc is exec.LookPath's shape, injectable for tests.
type LookPathFunc func(string) (string, error)

// fallbackDirs are install locations that may be missing from a daemon's
// PATH, which is fixed when the daemon starts: a bd installed afterwards in
// one of them is still found without a daemon restart. A variable so tests
// can stop a really installed bd from leaking in.
var fallbackDirs = func() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "go", "bin"))
	}
	return append(dirs, "/usr/local/bin", "/opt/homebrew/bin", "/home/linuxbrew/.linuxbrew/bin")
}

// SetFallbackDirs replaces the extra search directories and returns a
// function that restores them. It exists for tests in other packages.
func SetFallbackDirs(dirs ...string) (restore func()) {
	old := fallbackDirs
	fallbackDirs = func() []string { return dirs }
	return func() { fallbackDirs = old }
}

func findTool(name string, lookPath LookPathFunc) (string, bool) {
	if path, err := lookPath(name); err == nil {
		return path, true
	}
	for _, dir := range fallbackDirs() {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return path, true
		}
	}
	return "", false
}

// FindBd locates the bd executable.
func FindBd(lookPath LookPathFunc) (string, bool) { return findTool("bd", lookPath) }

// FindBv locates the bv viewer.
func FindBv(lookPath LookPathFunc) (string, bool) { return findTool("bv", lookPath) }

// ProbeTool reports whether a tool is installed and which version.
func ProbeTool(ctx context.Context, name string) Tool {
	path, ok := findTool(name, exec.LookPath)
	if !ok {
		return Tool{}
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.WaitDelay = ReadTimeout
	out, err := cmd.Output()
	if err != nil {
		return Tool{Installed: true, Path: path}
	}
	return Tool{Installed: true, Path: path, Version: parseVersion(string(out))}
}

// parseVersion picks the version number out of "bd version 1.3.4 (hash)" or
// "bv v0.29.0".
func parseVersion(out string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	for _, field := range strings.Fields(line) {
		v := strings.TrimPrefix(field, "v")
		if len(v) > 0 && v[0] >= '0' && v[0] <= '9' && strings.Contains(v, ".") {
			return v
		}
	}
	return line
}

// Probe turns candidate workspaces into a state. It asks bd about each one,
// which fills in the prefix and drops a .beads directory that holds no
// database (a fresh clone that has only the committed config.yaml). A
// workspace bd fails on for another reason is kept: the failure then
// surfaces, with bd's own message, on the command that needs it.
func (r Runner) Probe(ctx context.Context, candidates []Workspace) (State, []Workspace) {
	if _, err := r.binary(); err != nil {
		return StateNotInstalled, candidates
	}
	var out []Workspace
	for _, ws := range candidates {
		info, err := r.Where(ctx, ws)
		switch {
		case errors.Is(err, ErrNotInitialized):
			continue
		case err == nil && info.DatabasePath == "" && info.Prefix == "":
			continue
		case err == nil:
			ws.Prefix = info.Prefix
		}
		out = append(out, ws)
	}
	if len(out) == 0 {
		return StateNotInitialized, nil
	}
	return StateReady, out
}
