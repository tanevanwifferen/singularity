package beads

// Exec discipline. Every bd call goes through Runner.exec:
//   - an argument slice, never a shell string;
//   - a context with a timeout;
//   - BEADS_DIR set to the workspace, with any inherited beads override
//     removed, so the database used never depends on the daemon's own
//     environment or on how bd searches from a directory.
//
// User values are passed as --flag=value, so a value that starts with "-"
// cannot become a flag of its own. Comment bodies travel on stdin. Issue IDs
// are validated before they are used as positional arguments.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Timeouts per kind of call.
const (
	ReadTimeout  = 15 * time.Second
	WriteTimeout = 30 * time.Second
	InitTimeout  = 120 * time.Second
)

var (
	// ErrNotInstalled means no bd executable was found.
	ErrNotInstalled = errors.New("bd is not installed")
	// ErrNotInitialized means there is no beads database to work on.
	ErrNotInitialized = errors.New("no beads database (.beads) found")
	// ErrIssueNotFound means bd does not know the issue ID.
	ErrIssueNotFound = errors.New("beads issue not found")
)

// BdError is a failed bd command. Stderr is bd's own, passed through.
type BdError struct {
	Args     []string
	ExitCode int
	Stderr   string
	// Message is the error from bd's JSON output, when it printed one.
	Message string
}

func (e *BdError) Error() string {
	detail := e.Stderr
	if detail == "" {
		detail = e.Message
	}
	if detail == "" {
		detail = "no error output"
	}
	cmd := "bd"
	if len(e.Args) > 0 {
		cmd += " " + e.Args[0]
	}
	return fmt.Sprintf("%s failed (exit %d): %s", cmd, e.ExitCode, detail)
}

// Runner executes bd.
type Runner struct {
	// Bin is the bd executable. Empty means "find it on each call", which
	// is how a bd installed after daemon start gets picked up.
	Bin string
	// Env is the base environment; nil means os.Environ().
	Env []string
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidID reports whether id is safe to hand to bd as an argument.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// overrideVars are the environment variables that redirect bd to another
// database. They are removed before BEADS_DIR is set.
var overrideVars = []string{"BEADS_DIR", "BEADS_DB", "BD_DB"}

// CleanEnv returns env without any beads database override.
func CleanEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, o := range overrideVars {
			if name == o {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

func (r Runner) binary() (string, error) {
	if r.Bin != "" {
		return r.Bin, nil
	}
	if path, ok := FindBd(exec.LookPath); ok {
		return path, nil
	}
	return "", ErrNotInstalled
}

func (r Runner) baseEnv() []string {
	if r.Env != nil {
		return r.Env
	}
	return os.Environ()
}

// call is one bd invocation.
type call struct {
	dir      string
	beadsDir string // empty: leave BEADS_DIR unset (bd init)
	timeout  time.Duration
	stdin    string
	args     []string
	// plain suppresses the --json flag.
	plain bool
	// combined, when set, receives stdout and stderr together on success.
	combined *string
}

// exec runs bd and returns stdout. A failure is classified into
// ErrNotInstalled, ErrNotInitialized, ErrIssueNotFound or *BdError.
func (r Runner) exec(ctx context.Context, c call) ([]byte, error) {
	bin, err := r.binary()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	args := append([]string(nil), c.args...)
	if !c.plain {
		args = append(args, "--json")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = c.dir
	env := append(CleanEnv(r.baseEnv()), "NO_COLOR=1")
	if c.beadsDir != "" {
		env = append(env, "BEADS_DIR="+c.beadsDir)
	}
	cmd.Env = env
	if c.stdin != "" {
		cmd.Stdin = strings.NewReader(c.stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// A bd that leaves a child holding the pipes must not outlive the
	// timeout.
	cmd.WaitDelay = 2 * time.Second

	runErr := cmd.Run()
	if runErr == nil {
		if c.combined != nil {
			*c.combined = trimOutput(strings.TrimSpace(stdout.String()) + "\n" + stderr.String())
		}
		return stdout.Bytes(), nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, &BdError{Args: c.args, ExitCode: -1,
			Stderr: fmt.Sprintf("bd timed out after %s. %s", c.timeout, trimOutput(stderr.String()))}
	}
	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	return nil, classify(c.args, exitCode, stdout.Bytes(), stderr.String(), runErr)
}

// bdFailure is the JSON bd prints on stdout when a --json command fails.
type bdFailure struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
	Failed  []struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	} `json:"failed"`
}

// showNotFound is how `bd show` reports an unknown ID on stderr. It is
// anchored: the lifecycle gives up on a missing issue, so another failure
// that merely mentions something "not found" must not look like one.
var showNotFound = regexp.MustCompile(`(?m)^Issue [A-Za-z0-9][A-Za-z0-9._-]* not found`)

// classify turns a failed run into the matching error.
func classify(args []string, exitCode int, stdout []byte, stderr string, runErr error) error {
	var f bdFailure
	_ = json.Unmarshal(bytes.TrimSpace(stdout), &f)
	stderr = trimOutput(stderr)

	message := f.Error
	if f.Message != "" {
		message = f.Message
	}
	for _, failed := range f.Failed {
		message += "; " + failed.ID + ": " + failed.Error
	}

	all := strings.ToLower(f.Error + " " + message + " " + stderr)
	switch {
	case f.Error == "no_beads_directory", strings.Contains(all, "no beads database found"):
		return fmt.Errorf("%w: %s", ErrNotInitialized, firstNonEmpty(stderr, message))
	case strings.Contains(all, "no issue found matching"),
		strings.Contains(all, "no issues found matching"),
		showNotFound.MatchString(stderr):
		return fmt.Errorf("%w: %s", ErrIssueNotFound, firstNonEmpty(stderr, message))
	}
	if stderr == "" && message == "" && runErr != nil {
		stderr = runErr.Error()
	}
	return &BdError{Args: args, ExitCode: exitCode, Stderr: stderr, Message: message}
}

// CloseRefusal reports whether err is bd refusing to close an issue because
// of one of its guards (an open blocker, open children, another actor's
// hold), and returns bd's own sentence. Such a refusal stands until somebody
// changes the issue, unlike a failure worth simply trying again.
func CloseRefusal(err error) (string, bool) {
	var bdErr *BdError
	if !errors.As(err, &bdErr) {
		return "", false
	}
	for _, line := range strings.Split(bdErr.Stderr+"\n"+bdErr.Message, "\n") {
		if strings.Contains(line, "cannot close ") && strings.Contains(line, "--force") {
			return strings.TrimSpace(line), true
		}
	}
	return "", false
}

// maxErrorOutput bounds how much of bd's stderr is carried in an error.
const maxErrorOutput = 4 << 10

func trimOutput(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxErrorOutput {
		return "…" + s[len(s)-maxErrorOutput:]
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// decode unmarshals bd's stdout, naming the command when it is not what was
// expected.
func decode(args []string, data []byte, v any) error {
	if err := json.Unmarshal(bytes.TrimSpace(data), v); err != nil {
		return &BdError{Args: args, ExitCode: 0,
			Stderr: fmt.Sprintf("unexpected JSON from bd: %v", err)}
	}
	return nil
}
