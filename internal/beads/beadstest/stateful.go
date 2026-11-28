package beadstest

// A fake bd that keeps issues, for tests of writes that build on one another:
// a release only writes when bd shows the claim. It is the small binary of
// ./fakebd, built once per test process (fakebin.go); when that cannot be
// built, the test binary itself, run again. So a package that uses it needs
// `beadstest.Main(m)` as its TestMain (or `beadstest.ServeStateful()` first
// in its own). It
// copies what bd 1.3.4 does with the commands a feature run uses: list, show,
// update with its --if-status and --if-assignee guards (exit 13) and its
// refusal to reassign another actor's claim, and comment.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

const statefulEnv = "SINGL_STATEFUL_FAKE_BD"

type statefulData struct {
	Issues []beads.Issue `json:"issues"`
	// Comments are the bodies added to each issue.
	Comments map[string][]string `json:"comments"`
	Failures []failure           `json:"failures"`
	// Writes are the update and comment calls, in order.
	Writes [][]string `json:"writes"`
}

type failure struct {
	// Match are arguments a call must all carry to fail.
	Match []string `json:"match"`
	// Applied makes the write happen before the failure is reported, as
	// when bd is cut off after its commit.
	Applied bool `json:"applied"`
	// Taker, when set, makes this no failure: just before the call, the
	// actor takes issue Taken.
	Taker string `json:"taker,omitempty"`
	Taken string `json:"taken,omitempty"`
}

// Stateful is one installed stateful fake bd.
type Stateful struct {
	t   *testing.T
	dir string
}

// NewStateful puts a bd that holds issues first on PATH.
func NewStateful(t *testing.T, issues ...beads.Issue) *Stateful {
	t.Helper()
	self, err := fakeBinary()
	if err != nil {
		t.Logf("the test binary serves the fake bd: %v", err)
		if self, err = os.Executable(); err != nil {
			t.Fatal(err)
		}
	}
	s := &Stateful{t: t, dir: t.TempDir()}
	script := fmt.Sprintf("#!/bin/sh\n%s=%q exec %q \"$@\"\n", statefulEnv, s.dir, self)
	if err := os.WriteFile(filepath.Join(s.dir, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.save(statefulData{Issues: issues})
	t.Setenv("PATH", s.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// When the test binary serves bd, each bd call runs it again. Built with
	// -race, a binary sleeps one second at exit for the race reports unless
	// told not to, and a feature test makes hundreds of bd calls. The test
	// binary itself read GORACE when it started, so this changes only the
	// bd runs.
	gorace := "atexit_sleep_ms=0"
	if old := os.Getenv("GORACE"); old != "" {
		gorace = old + " " + gorace
	}
	t.Setenv("GORACE", gorace)
	t.Cleanup(beads.SetFallbackDirs())
	return s
}

func loadStateful(dir string) (statefulData, error) {
	var d statefulData
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err == nil {
		err = json.Unmarshal(data, &d)
	}
	return d, err
}

func saveStateful(dir string, d statefulData) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "state.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "state.json"))
}

func (s *Stateful) load() statefulData {
	s.t.Helper()
	d, err := loadStateful(s.dir)
	if err != nil {
		s.t.Fatal(err)
	}
	return d
}

func (s *Stateful) save(d statefulData) {
	s.t.Helper()
	if err := saveStateful(s.dir, d); err != nil {
		s.t.Fatal(err)
	}
}

// Issue returns an issue as bd has it now.
func (s *Stateful) Issue(id string) beads.Issue {
	s.t.Helper()
	d := s.load()
	i := find(d.Issues, id)
	if i < 0 {
		s.t.Fatalf("no issue %s", id)
	}
	return d.Issues[i]
}

// Edit changes the issues behind the daemon's back.
func (s *Stateful) Edit(change func(issues []beads.Issue) []beads.Issue) {
	s.t.Helper()
	d := s.load()
	d.Issues = change(d.Issues)
	s.save(d)
}

// Change changes one issue behind the daemon's back.
func (s *Stateful) Change(id string, change func(*beads.Issue)) {
	s.t.Helper()
	s.Edit(func(issues []beads.Issue) []beads.Issue {
		i := find(issues, id)
		if i < 0 {
			s.t.Fatalf("no issue %s", id)
		}
		change(&issues[i])
		return issues
	})
}

// FailWhen makes every call that carries all of match fail with exit 1. With
// applied, the write happens first.
func (s *Stateful) FailWhen(applied bool, match ...string) {
	s.t.Helper()
	d := s.load()
	d.Failures = append(d.Failures, failure{Match: match, Applied: applied})
	s.save(d)
}

// TakeBefore lets actor take issue id just before the first call that
// carries all of match, as another process would.
func (s *Stateful) TakeBefore(id, actor string, match ...string) {
	s.t.Helper()
	d := s.load()
	d.Failures = append(d.Failures, failure{Match: match, Taker: actor, Taken: id})
	s.save(d)
}

// Heal removes every failure.
func (s *Stateful) Heal() {
	s.t.Helper()
	d := s.load()
	d.Failures = nil
	s.save(d)
}

// Comments are the comments added to an issue.
func (s *Stateful) Comments(id string) []string {
	s.t.Helper()
	return s.load().Comments[id]
}

// Writes are the update and comment calls so far.
func (s *Stateful) Writes() [][]string {
	s.t.Helper()
	return s.load().Writes
}

func find(issues []beads.Issue, id string) int {
	return slices.IndexFunc(issues, func(i beads.Issue) bool { return i.ID == id })
}

// ServeStateful answers as bd when this process was started as the stateful
// fake, and then does not return.
func ServeStateful() {
	dir := os.Getenv(statefulEnv)
	if dir == "" {
		return
	}
	os.Exit(serve(dir, os.Args[1:]))
}

func flagValue(args []string, name string) (string, bool) {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

func reply(v any) int {
	if err := json.NewEncoder(os.Stdout).Encode(v); err != nil {
		return 1
	}
	return 0
}

func bdError(code int, format string, args ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	return code
}

func serve(dir string, args []string) int {
	if len(args) == 0 {
		return 2
	}
	if args[0] == "--version" {
		fmt.Println("bd version 1.3.4 (stateful fake)")
		return 0
	}
	d, err := loadStateful(dir)
	if err != nil {
		return bdError(1, "%v", err)
	}
	var failing *failure
	for i, f := range d.Failures {
		if slices.ContainsFunc(f.Match, func(m string) bool { return !slices.Contains(args, m) }) {
			continue
		}
		if f.Taker == "" {
			failing = &d.Failures[i]
			continue
		}
		if n := find(d.Issues, f.Taken); n >= 0 {
			d.Issues[n].Status, d.Issues[n].Assignee = "in_progress", f.Taker
			d.Failures = slices.Delete(d.Failures, i, i+1)
			if err := saveStateful(dir, d); err != nil {
				return bdError(1, "%v", err)
			}
		}
		break
	}
	write := args[0] == "update" || args[0] == "comment" || args[0] == "close"
	if failing != nil && !(write && failing.Applied) {
		return bdError(1, "injected failure of bd %s", args[0])
	}
	code := run(&d, args)
	if write && code == 0 {
		d.Writes = append(d.Writes, args)
		if err := saveStateful(dir, d); err != nil {
			return bdError(1, "%v", err)
		}
	}
	if failing != nil {
		return bdError(1, "injected failure of bd %s after the write", args[0])
	}
	return code
}

func run(d *statefulData, args []string) int {
	switch args[0] {
	case "where":
		beadsDir := os.Getenv("BEADS_DIR")
		prefix, err := os.ReadFile(filepath.Join(beadsDir, "prefix"))
		if err != nil {
			fmt.Println(Fixture("where_none.json"))
			return 1
		}
		return reply(map[string]string{"path": beadsDir, "database_path": beadsDir + "/db", "prefix": string(prefix)})
	case "list":
		return reply(d.Issues)
	case "show":
		id, _ := flagValue(args, "--id")
		if i := find(d.Issues, id); i >= 0 {
			return reply([]beads.Issue{shown(d, d.Issues[i], slices.Contains(args, "--include-comments"))})
		}
		return bdError(1, "Issue %s not found", id)
	}
	if len(args) < 2 {
		return bdError(2, "unsupported: %v", args)
	}
	id := args[1]
	i := find(d.Issues, id)
	if i < 0 {
		return bdError(1, "no issue found matching %q", id)
	}
	switch args[0] {
	case "comment":
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return bdError(1, "%v", err)
		}
		if d.Comments == nil {
			d.Comments = map[string][]string{}
		}
		d.Comments[id] = append(d.Comments[id], string(body))
		return reply(beads.Comment{ID: strconv.Itoa(len(d.Comments[id])), IssueID: id, Text: string(body)})
	case "update":
		return update(&d.Issues[i], args)
	case "close":
		return closeIssue(d, i, args)
	}
	return bdError(2, "unsupported: %v", args)
}

// closeIssue closes as bd 1.3.4 does: a closed issue stays as it is, with
// its first reason (exit 0); it refuses another actor's claim, an open
// blocking dependency and an open child, unless --force is given.
func closeIssue(d *statefulData, i int, args []string) int {
	issue := &d.Issues[i]
	if issue.Status == "closed" {
		return reply([]beads.Issue{*issue})
	}
	actor, _ := flagValue(args, "--actor")
	force := slices.Contains(args, "--force")
	if !force && issue.Status == "in_progress" && issue.Assignee != "" && issue.Assignee != actor {
		return bdError(1, "cannot close %s: assignee is %q, actor is %q; reclaim or use --force to override",
			issue.ID, issue.Assignee, actor)
	}
	var blockers []string
	for _, dep := range issue.Dependencies {
		switch dep.Kind() {
		case "blocks", "conditional-blocks", "waits-for":
			if n := find(d.Issues, dep.TargetID()); n >= 0 && d.Issues[n].Status != "closed" {
				blockers = append(blockers, dep.TargetID())
			}
		}
	}
	if !force && len(blockers) > 0 {
		return bdError(1, "cannot close blocked issue: %s is blocked by [%s] (use --force to override)",
			issue.ID, strings.Join(blockers, " "))
	}
	children := 0
	for _, other := range d.Issues {
		for _, dep := range other.Dependencies {
			if dep.Kind() == "parent-child" && dep.TargetID() == issue.ID && other.Status != "closed" {
				children++
			}
		}
	}
	if !force && children > 0 {
		return bdError(1, "cannot close %s: %d open child issue(s); close children first or use --force to override",
			issue.ID, children)
	}
	issue.Status = "closed"
	issue.CloseReason, _ = flagValue(args, "--reason")
	return reply([]beads.Issue{*issue})
}

// shown is an issue in the shape of `bd show`: each dependency embeds the
// issue depended on.
func shown(d *statefulData, issue beads.Issue, comments bool) beads.Issue {
	var deps []beads.Dependency
	for _, dep := range issue.Dependencies {
		out := beads.Dependency{ID: dep.TargetID(), DependencyType: dep.Kind()}
		if i := find(d.Issues, dep.TargetID()); i >= 0 {
			to := d.Issues[i]
			out.Title, out.Status, out.IssueType, out.CloseReason = to.Title, to.Status, to.IssueType, to.CloseReason
		}
		deps = append(deps, out)
	}
	issue.Dependencies = deps
	if comments {
		for n, text := range d.Comments[issue.ID] {
			issue.Comments = append(issue.Comments,
				beads.Comment{ID: strconv.Itoa(n + 1), IssueID: issue.ID, Text: text})
		}
	}
	return issue
}

func update(issue *beads.Issue, args []string) int {
	if want, ok := flagValue(args, "--if-status"); ok && issue.Status != want {
		return bdError(13, "Error updating %s: status mismatch", issue.ID)
	}
	if want, ok := flagValue(args, "--if-assignee"); ok && issue.Assignee != want {
		return bdError(13, "Error updating %s: assignee mismatch", issue.ID)
	}
	actor, _ := flagValue(args, "--actor")
	assignee, reassign := flagValue(args, "--assignee")
	if reassign && assignee != issue.Assignee && issue.Status == "in_progress" &&
		issue.Assignee != "" && issue.Assignee != actor {
		return bdError(1, "cannot reassign %s: held by %q (in_progress)", issue.ID, issue.Assignee)
	}
	if status, ok := flagValue(args, "--status"); ok {
		issue.Status = status
	}
	if reassign {
		issue.Assignee = assignee
	}
	metadata := beads.Metadata{}
	for k, v := range issue.Metadata {
		metadata[k] = v
	}
	for _, a := range args {
		if kv, ok := strings.CutPrefix(a, "--set-metadata="); ok {
			k, v, _ := strings.Cut(kv, "=")
			metadata[k] = v
		}
		if k, ok := strings.CutPrefix(a, "--unset-metadata="); ok {
			delete(metadata, k)
		}
		if label, ok := strings.CutPrefix(a, "--add-label="); ok && !slices.Contains(issue.Labels, label) {
			issue.Labels = append(slices.Clone(issue.Labels), label)
		}
		if label, ok := strings.CutPrefix(a, "--remove-label="); ok {
			issue.Labels = slices.DeleteFunc(issue.Labels, func(l string) bool { return l == label })
		}
	}
	issue.Metadata = metadata
	if len(metadata) == 0 {
		issue.Metadata = nil
	}
	return reply([]beads.Issue{*issue})
}
