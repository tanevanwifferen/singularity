// Package beadstest puts a fake `bd` executable on PATH for tests. The fake
// prints captured real `bd --json` output (testdata/, bd 1.3.4) and records
// every call. It is shared by the tests of the domain package, the service,
// the CLI and the lifecycle.
package beadstest

import (
	"embed"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

//go:embed testdata
var fixtures embed.FS

// Fixture returns one captured bd output.
func Fixture(name string) string {
	data, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// script answers each bd subcommand from files in its own directory. A file
// in $BEADS_DIR overrides the shared one, so two workspaces can answer
// differently. "<cmd>.exit" makes the command fail with that status.
const script = `#!/bin/sh
here=%HERE%
cmd="$1"
case "$cmd" in
  --version) cmd=version ;;
  dep) cmd="dep_$2" ;;
esac
input=""
case " $* " in *" --stdin "*) input=$(/bin/cat) ;; esac
{
  printf '%s\037%s' "$(pwd)" "${BEADS_DIR-<unset>}"
  for a in "$@"; do printf '\037%s' "$a"; done
  printf '\035%s\036' "$input"
} >> "$here/calls.log"
src="$here"
if [ -n "${BEADS_DIR-}" ] && { [ -f "$BEADS_DIR/fake.$cmd.out" ] || [ -f "$BEADS_DIR/fake.$cmd.exit" ]; }; then
  src="$BEADS_DIR"; name="fake.$cmd"
else
  name="$cmd"
fi
if [ "$cmd" = where ] && [ ! -f "$src/$name.out" ]; then
  if [ -z "${BEADS_DIR-}" ] || [ ! -d "$BEADS_DIR" ]; then
    /bin/cat "$here/where_none.json"; exit 1
  fi
  prefix=t
  [ -f "$BEADS_DIR/prefix" ] && prefix=$(/bin/cat "$BEADS_DIR/prefix")
  printf '{"database_path":"%s/embeddeddolt","path":"%s","prefix":"%s","schema_version":1}\n' "$BEADS_DIR" "$BEADS_DIR" "$prefix"
  exit 0
fi
[ -f "$src/$name.err" ] && /bin/cat "$src/$name.err" >&2
[ -f "$src/$name.out" ] && /bin/cat "$src/$name.out"
if [ -f "$src/$name.exit" ]; then exit "$(/bin/cat "$src/$name.exit")"; fi
exit 0
`

// Fake is one installed fake bd.
type Fake struct {
	t *testing.T
	// Dir holds the script, its canned outputs and the call log. It is the
	// first entry of PATH.
	Dir string
}

// Call is one recorded invocation.
type Call struct {
	Cwd      string
	BeadsDir string
	Args     []string
	Stdin    string
}

// Command is the subcommand, "dep add" / "dep remove" included.
func (c Call) Command() string {
	if len(c.Args) == 0 {
		return ""
	}
	if c.Args[0] == "dep" && len(c.Args) > 1 {
		return "dep " + c.Args[1]
	}
	return c.Args[0]
}

// Has reports whether the call carried exactly this argument.
func (c Call) Has(arg string) bool {
	for _, a := range c.Args {
		if a == arg {
			return true
		}
	}
	return false
}

// New installs a fake bd with the default captured answers. PATH keeps its
// old entries behind the fake, so git still works, and the fallback search
// directories are cleared so a really installed bd or bv cannot leak in.
func New(t *testing.T) *Fake {
	t.Helper()
	dir := t.TempDir()
	f := &Fake{t: t, Dir: dir}
	f.writeFile("bd", strings.Replace(script, "%HERE%", strconv.Quote(dir), 1), 0o755)
	f.writeFile("where_none.json", Fixture("where_none.json"), 0o644)
	for cmd, fixture := range map[string]string{
		"version": "version.txt", "list": "list.json", "ready": "ready.json",
		"show": "show.json", "create": "create.json", "update": "update.json",
		"close": "close.json", "comment": "comment.json", "status": "status.json",
		"dep_add": "dep_add.json", "dep_remove": "dep_remove.json",
	} {
		f.Set(cmd, Fixture(fixture))
	}
	f.Set("export", "")
	f.Set("init", "bd initialized")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(beads.SetFallbackDirs())
	return f
}

func (f *Fake) writeFile(name, content string, mode os.FileMode) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, name), []byte(content), mode); err != nil {
		f.t.Fatal(err)
	}
}

// Set makes cmd succeed with stdout. cmd is the subcommand ("show",
// "dep_add", "version").
func (f *Fake) Set(cmd, stdout string) {
	f.t.Helper()
	_ = os.Remove(filepath.Join(f.Dir, cmd+".exit"))
	_ = os.Remove(filepath.Join(f.Dir, cmd+".err"))
	f.writeFile(cmd+".out", stdout, 0o644)
}

// Fail makes cmd exit with code after printing stdout and stderr.
func (f *Fake) Fail(cmd string, code int, stdout, stderr string) {
	f.t.Helper()
	f.writeFile(cmd+".out", stdout, 0o644)
	f.writeFile(cmd+".err", stderr, 0o644)
	f.writeFile(cmd+".exit", strconv.Itoa(code), 0o644)
}

// Calls returns every recorded invocation in order.
func (f *Fake) Calls() []Call {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.Dir, "calls.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var out []Call
	for _, record := range strings.Split(string(data), "\x1e") {
		if record == "" {
			continue
		}
		head, stdin, _ := strings.Cut(record, "\x1d")
		fields := strings.Split(head, "\x1f")
		out = append(out, Call{Cwd: fields[0], BeadsDir: fields[1], Args: fields[2:], Stdin: stdin})
	}
	return out
}

// CallsTo returns the recorded invocations of one subcommand.
func (f *Fake) CallsTo(command string) []Call {
	f.t.Helper()
	var out []Call
	for _, c := range f.Calls() {
		if c.Command() == command {
			out = append(out, c)
		}
	}
	return out
}

// Reset forgets the recorded calls.
func (f *Fake) Reset() { _ = os.Remove(filepath.Join(f.Dir, "calls.log")) }

// Workspace makes dir a beads workspace the fake recognises, with prefix as
// its issue prefix, and returns the .beads path.
func Workspace(t *testing.T, dir, prefix string) string {
	t.Helper()
	beadsDir := filepath.Join(dir, beads.DirName)
	if err := os.MkdirAll(beadsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "prefix"), []byte(prefix), 0o644); err != nil {
		t.Fatal(err)
	}
	return beadsDir
}

// NoBd removes every way of finding bd or bv: PATH holds only git.
func NoBd(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if git, err := exec.LookPath("git"); err == nil {
		if err := os.Symlink(git, filepath.Join(dir, "git")); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Cleanup(beads.SetFallbackDirs())
}

// GitRepo makes dir a git repository with one commit.
func GitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		Git(t, dir, args...)
	}
}

// Git runs git in dir and fails the test when it fails.
func Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
