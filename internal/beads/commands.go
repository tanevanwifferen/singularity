package beads

// One method per bd command singularity uses. Flags and JSON shapes follow
// bd 1.3.4 as captured in testdata/.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

func (r Runner) read(ctx context.Context, ws Workspace, out any, args ...string) error {
	data, err := r.exec(ctx, call{dir: ws.Dir, beadsDir: ws.BeadsDir, timeout: ReadTimeout, args: args})
	if err != nil {
		return err
	}
	return decode(args, data, out)
}

func (r Runner) write(ctx context.Context, ws Workspace, stdin string, out any, args ...string) error {
	data, err := r.exec(ctx, call{dir: ws.Dir, beadsDir: ws.BeadsDir, timeout: WriteTimeout, stdin: stdin, args: args})
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return decode(args, data, out)
}

func checkIDs(ids ...string) error {
	for _, id := range ids {
		if !ValidID(id) {
			return fmt.Errorf("%w: invalid issue id %q", ErrIssueNotFound, id)
		}
	}
	return nil
}

// first returns the single issue of a command that answers with an array.
func first(args []string, issues []Issue) (*Issue, error) {
	if len(issues) == 0 {
		return nil, &BdError{Args: args, Stderr: "bd returned no issue"}
	}
	return &issues[0], nil
}

// WhereInfo is `bd where --json`.
type WhereInfo struct {
	Path         string `json:"path"`
	DatabasePath string `json:"database_path"`
	Prefix       string `json:"prefix"`
}

// Where reports which database bd uses for ws.
func (r Runner) Where(ctx context.Context, ws Workspace) (*WhereInfo, error) {
	var info WhereInfo
	if err := r.read(ctx, ws, &info, "where"); err != nil {
		return nil, err
	}
	return &info, nil
}

func filterArgs(cmd string, f ListFilter) []string {
	args := []string{cmd}
	if f.Status != "" {
		args = append(args, "--status="+f.Status)
	}
	if f.Priority != "" {
		args = append(args, "--priority="+strings.TrimPrefix(strings.ToUpper(f.Priority), "P"))
	}
	for _, label := range f.Labels {
		if label != "" {
			args = append(args, "--label="+label)
		}
	}
	if f.Assignee != "" {
		args = append(args, "--assignee="+f.Assignee)
	}
	switch {
	case f.Limit > 0:
		args = append(args, "--limit="+strconv.Itoa(f.Limit))
	case f.Limit < 0:
		args = append(args, "--limit=0")
	}
	return args
}

// List runs `bd list`.
func (r Runner) List(ctx context.Context, ws Workspace, f ListFilter) ([]Issue, error) {
	args := filterArgs("list", f)
	if f.All {
		args = append(args, "--all")
	}
	var issues []Issue
	if err := r.read(ctx, ws, &issues, args...); err != nil {
		return nil, err
	}
	return issues, nil
}

// Every returns every issue of ws with its dependency edges, in one call.
// `bd list --all` still hides gates, infrastructure beads, templates and
// wisps; they are asked for too, because a dependency may point at one.
func (r Runner) Every(ctx context.Context, ws Workspace) ([]Issue, error) {
	var issues []Issue
	if err := r.read(ctx, ws, &issues, "list", "--all", "--include-gates", "--include-infra",
		"--include-templates", "--include-ephemeral", "--limit=0"); err != nil {
		return nil, err
	}
	return issues, nil
}

// Ready runs `bd ready`: the open issues with no unfinished blocker. It has
// no status filter.
func (r Runner) Ready(ctx context.Context, ws Workspace, f ListFilter) ([]Issue, error) {
	f.Status = ""
	var issues []Issue
	if err := r.read(ctx, ws, &issues, filterArgs("ready", f)...); err != nil {
		return nil, err
	}
	return issues, nil
}

// Show returns one issue with its dependencies and comments.
func (r Runner) Show(ctx context.Context, ws Workspace, id string) (*Issue, error) {
	if err := checkIDs(id); err != nil {
		return nil, err
	}
	args := []string{"show", "--id=" + id, "--include-comments"}
	var issues []Issue
	if err := r.read(ctx, ws, &issues, args...); err != nil {
		return nil, err
	}
	return first(args, issues)
}

// Create files a new issue.
func (r Runner) Create(ctx context.Context, ws Workspace, spec CreateSpec, actor string) (*Issue, error) {
	args := []string{"create", "--title=" + spec.Title}
	if spec.Description != "" {
		args = append(args, "--description="+spec.Description)
	}
	if spec.Type != "" {
		args = append(args, "--type="+spec.Type)
	}
	if spec.Priority != "" {
		args = append(args, "--priority="+spec.Priority)
	}
	if len(spec.Labels) > 0 {
		args = append(args, "--labels="+strings.Join(spec.Labels, ","))
	}
	if len(spec.Deps) > 0 {
		args = append(args, "--deps="+strings.Join(spec.Deps, ","))
	}
	args = appendActor(args, actor)
	var issue Issue
	if err := r.write(ctx, ws, "", &issue, args...); err != nil {
		return nil, err
	}
	return &issue, nil
}

func appendActor(args []string, actor string) []string {
	if actor != "" {
		args = append(args, "--actor="+actor)
	}
	return args
}

// Update changes the fields spec names. actor is empty for a user's own
// update, which bd then attributes to the user.
func (r Runner) Update(ctx context.Context, ws Workspace, id string, spec UpdateSpec, actor string) (*Issue, error) {
	if err := checkIDs(id); err != nil {
		return nil, err
	}
	args := []string{"update", id}
	for _, field := range []struct {
		flag  string
		value *string
	}{
		{"--status=", spec.Status},
		{"--priority=", spec.Priority},
		{"--assignee=", spec.Assignee},
		{"--title=", spec.Title},
		{"--description=", spec.Description},
	} {
		if field.value != nil {
			args = append(args, field.flag+*field.value)
		}
	}
	args = appendActor(args, actor)
	var issues []Issue
	if err := r.write(ctx, ws, "", &issues, args...); err != nil {
		return nil, err
	}
	return first(args, issues)
}

// Claim sets an issue to in_progress and assigns it to actor. bd's own
// --claim is not used: it takes a five-minute lease that `bd reclaim` hands
// back to the ready queue, and flows run far longer than that. bd refuses
// the update when another actor holds the issue.
func (r Runner) Claim(ctx context.Context, ws Workspace, id, actor string) (*Issue, error) {
	status := "in_progress"
	return r.Update(ctx, ws, id, UpdateSpec{Status: &status, Assignee: &actor}, actor)
}

// Close closes an issue. force overrides bd's refusal to close an issue
// another actor holds, among other guards.
func (r Runner) Close(ctx context.Context, ws Workspace, id, reason, actor string, force bool) (*Issue, error) {
	if err := checkIDs(id); err != nil {
		return nil, err
	}
	args := []string{"close", id}
	if reason != "" {
		args = append(args, "--reason="+reason)
	}
	if force {
		args = append(args, "--force")
	}
	args = appendActor(args, actor)
	var issues []Issue
	if err := r.write(ctx, ws, "", &issues, args...); err != nil {
		return nil, err
	}
	return first(args, issues)
}

// Comment adds a comment. The body travels on stdin.
func (r Runner) Comment(ctx context.Context, ws Workspace, id, body, actor string) (*Comment, error) {
	if err := checkIDs(id); err != nil {
		return nil, err
	}
	args := appendActor([]string{"comment", id, "--stdin"}, actor)
	var comment Comment
	if err := r.write(ctx, ws, body, &comment, args...); err != nil {
		return nil, err
	}
	return &comment, nil
}

// DepAdd makes id depend on dependsOn. kind is optional (bd: "blocks").
func (r Runner) DepAdd(ctx context.Context, ws Workspace, id, dependsOn, kind string) error {
	if err := checkIDs(id, dependsOn); err != nil {
		return err
	}
	args := []string{"dep", "add", id, dependsOn}
	if kind != "" {
		args = append(args, "--type="+kind)
	}
	return r.write(ctx, ws, "", nil, args...)
}

// DepRemove drops the dependency of id on dependsOn.
func (r Runner) DepRemove(ctx context.Context, ws Workspace, id, dependsOn string) error {
	if err := checkIDs(id, dependsOn); err != nil {
		return err
	}
	return r.write(ctx, ws, "", nil, "dep", "remove", id, dependsOn)
}

// Status returns the issue counts of ws.
func (r Runner) Status(ctx context.Context, ws Workspace) (Summary, error) {
	var out struct {
		Summary Summary `json:"summary"`
	}
	if err := r.read(ctx, ws, &out, "status"); err != nil {
		return Summary{}, err
	}
	return out.Summary, nil
}

// Export writes the issues as JSONL, the file the bv viewer reads. It does
// not change any bd configuration (export.auto stays as the user set it).
func (r Runner) Export(ctx context.Context, ws Workspace, path string) error {
	return r.write(ctx, ws, "", nil, "export", "--output="+path)
}

// InitArgs is the argument vector of `bd init`, without the executable.
func InitArgs(prefix string) []string {
	args := []string{"init", "--non-interactive"}
	if prefix != "" {
		args = append(args, "--prefix="+prefix)
	}
	return args
}

// Init runs `bd init` in dir and returns what it printed. BEADS_DIR is left
// unset: init creates the database, so there is none to point at.
func (r Runner) Init(ctx context.Context, dir, prefix string) (string, error) {
	var output string
	_, err := r.exec(ctx, call{dir: dir, timeout: InitTimeout, args: InitArgs(prefix), plain: true, combined: &output})
	if err != nil {
		return "", err
	}
	return output, nil
}
