// Package beads is the domain layer for beads (https://github.com/steveyegge/beads),
// the issue tracker for coding agents. It shells out to the `bd` CLI with
// --json and owns every rule singularity applies to it: which .beads
// directory belongs to a project, what state that workspace is in, how bd is
// executed, how it is installed, and the one paragraph agents are told.
//
// The types keep bd's own snake_case tags, so one definition travels from
// bd's stdout to the daemon's wire format. They were built from captured
// `bd --json` output (bd 1.3.4, see testdata/), and decoding is deliberately
// tolerant of unknown fields: bd's JSON is not a frozen API.
//
// There is no "current repository" state anywhere in this package. Every
// call names the workspace it runs against.
package beads

import "time"

// State is whether beads can be used for a project or repository.
type State string

const (
	// StateReady means bd is installed and a .beads database was found.
	StateReady State = "ready"
	// StateNotInitialized means bd is installed but there is no .beads.
	StateNotInitialized State = "not_initialized"
	// StateNotInstalled means no bd executable was found.
	StateNotInstalled State = "not_installed"
)

// Actor is the one beads identity the daemon acts as. bd refuses to close or
// reassign an in_progress issue that another actor holds, so the claim at
// the start of a flow and the close at its end have to use the same name.
const Actor = "singularity"

// Issue is one beads issue, in bd's own JSON shape.
type Issue struct {
	ID                 string       `json:"id"`
	Title              string       `json:"title"`
	Description        string       `json:"description,omitempty"`
	Design             string       `json:"design,omitempty"`
	AcceptanceCriteria string       `json:"acceptance_criteria,omitempty"`
	Notes              string       `json:"notes,omitempty"`
	Status             string       `json:"status"`
	Priority           int          `json:"priority"`
	IssueType          string       `json:"issue_type,omitempty"`
	Assignee           string       `json:"assignee,omitempty"`
	Owner              string       `json:"owner,omitempty"`
	Labels             []string     `json:"labels,omitempty"`
	Dependencies       []Dependency `json:"dependencies,omitempty"`
	Comments           []Comment    `json:"comments,omitempty"`
	CreatedAt          *time.Time   `json:"created_at,omitempty"`
	CreatedBy          string       `json:"created_by,omitempty"`
	UpdatedAt          *time.Time   `json:"updated_at,omitempty"`
	StartedAt          *time.Time   `json:"started_at,omitempty"`
	ClosedAt           *time.Time   `json:"closed_at,omitempty"`
	DeferUntil         *time.Time   `json:"defer_until,omitempty"`
	CloseReason        string       `json:"close_reason,omitempty"`
	DependencyCount    int          `json:"dependency_count,omitempty"`
	DependentCount     int          `json:"dependent_count,omitempty"`
	CommentCount       int          `json:"comment_count,omitempty"`
	Metadata           Metadata     `json:"metadata,omitempty"`
	Ephemeral          bool         `json:"ephemeral,omitempty"`
	IsTemplate         bool         `json:"is_template,omitempty"`

	// Repo is singularity's addition, not bd's: the project repo an issue
	// came from when several per-repo workspaces contribute to one list.
	// Empty for a project-root or bare-repo workspace.
	Repo string `json:"repo,omitempty"`
}

// Dependency is one dependency edge. bd emits two different shapes and this
// type decodes both: `list`/`ready` give the edge (issue_id, depends_on_id,
// type), while `show` embeds the other issue (id, title, status, ...) and
// adds dependency_type.
type Dependency struct {
	IssueID     string `json:"issue_id,omitempty"`
	DependsOnID string `json:"depends_on_id,omitempty"`
	Type        string `json:"type,omitempty"`
	// Metadata is the edge's own, in the first shape only.
	Metadata EdgeMetadata `json:"metadata,omitempty"`

	ID             string `json:"id,omitempty"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status,omitempty"`
	DependencyType string `json:"dependency_type,omitempty"`
	// IssueType and CloseReason are the depended-on issue's, in the second
	// shape only.
	IssueType   string `json:"issue_type,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
}

// TargetID is the issue depended on, whichever shape the edge arrived in.
func (d Dependency) TargetID() string {
	if d.DependsOnID != "" {
		return d.DependsOnID
	}
	return d.ID
}

// Kind is the dependency type ("blocks", "parent-child", ...).
func (d Dependency) Kind() string {
	if d.DependencyType != "" {
		return d.DependencyType
	}
	return d.Type
}

// Comment is one comment on an issue.
type Comment struct {
	ID        string     `json:"id"`
	IssueID   string     `json:"issue_id"`
	Author    string     `json:"author,omitempty"`
	Text      string     `json:"text"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

// Summary is the `summary` object of `bd status --json`.
type Summary struct {
	TotalIssues      int `json:"total_issues"`
	OpenIssues       int `json:"open_issues"`
	InProgressIssues int `json:"in_progress_issues"`
	ClosedIssues     int `json:"closed_issues"`
	BlockedIssues    int `json:"blocked_issues"`
	ReadyIssues      int `json:"ready_issues"`
	DeferredIssues   int `json:"deferred_issues"`
	PinnedIssues     int `json:"pinned_issues"`
}

// Counts is issue counts by status, summed over a target's workspaces.
type Counts struct {
	Open       int `json:"open"`
	Ready      int `json:"ready"`
	InProgress int `json:"in_progress"`
	Blocked    int `json:"blocked"`
	Closed     int `json:"closed"`
	Deferred   int `json:"deferred"`
	Total      int `json:"total"`
}

// Add accumulates one workspace's summary.
func (c *Counts) Add(s Summary) {
	c.Open += s.OpenIssues
	c.Ready += s.ReadyIssues
	c.InProgress += s.InProgressIssues
	c.Blocked += s.BlockedIssues
	c.Closed += s.ClosedIssues
	c.Deferred += s.DeferredIssues
	c.Total += s.TotalIssues
}

// Workspace is one beads database.
type Workspace struct {
	// Repo is the project repo that owns the workspace; empty for a
	// project-root workspace or a bare repository.
	Repo string `json:"repo,omitempty"`
	// Dir is the directory that contains .beads. bd runs there.
	Dir string `json:"dir"`
	// BeadsDir is the absolute path of the .beads directory.
	BeadsDir string `json:"beads_dir"`
	// Prefix is the issue ID prefix, without the dash.
	Prefix string `json:"prefix,omitempty"`
}

// Resolution is the answer to "where are this target's beads, and can they
// be used?".
type Resolution struct {
	// Project is the project handle, empty for a bare repository.
	Project     string `json:"project,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	// Repo is the main checkout of a bare repository.
	Repo string `json:"repo,omitempty"`
	// Root is the project root, or the bare repository's main checkout.
	Root  string `json:"root,omitempty"`
	State State  `json:"state"`
	// Workspaces is ordered: the first is the primary one, which is the
	// workspace of the repo the caller named when it named one.
	Workspaces []Workspace `json:"workspaces,omitempty"`
	BdPath     string      `json:"bd_path,omitempty"`
	BdVersion  string      `json:"bd_version,omitempty"`
	// Owners lists every project handle that owns the path that was
	// resolved, best match first. One repo can be part of several projects.
	Owners []string `json:"owners,omitempty"`
}

// Primary returns the first workspace, or the zero value when there is none.
func (r *Resolution) Primary() Workspace {
	if r == nil || len(r.Workspaces) == 0 {
		return Workspace{}
	}
	return r.Workspaces[0]
}

// Prefixes lists the known issue prefixes in workspace order.
func (r *Resolution) Prefixes() []string {
	var out []string
	if r == nil {
		return out
	}
	for _, w := range r.Workspaces {
		if w.Prefix != "" {
			out = append(out, w.Prefix)
		}
	}
	return out
}

// BeadsDirs lists the .beads directories in workspace order.
func (r *Resolution) BeadsDirs() []string {
	var out []string
	if r == nil {
		return out
	}
	for _, w := range r.Workspaces {
		out = append(out, w.BeadsDir)
	}
	return out
}

// ProjectState is the beads state of one project or repository, as shown in
// `project status`, `singl prime` and `beads status`.
type ProjectState struct {
	Project     string      `json:"project,omitempty"`
	ProjectName string      `json:"project_name,omitempty"`
	State       State       `json:"state"`
	Prefix      string      `json:"prefix,omitempty"`
	BeadsDir    string      `json:"beads_dir,omitempty"`
	Workspaces  []Workspace `json:"workspaces,omitempty"`
	// Counts is set only when State is ready and `bd status` answered.
	Counts *Counts `json:"counts,omitempty"`
	// Error says why counts are missing for a ready workspace.
	Error string `json:"error,omitempty"`
}

// Tool is the installation state of bd or bv.
type Tool struct {
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
}

// Status is the full answer to `singl beads status`.
type Status struct {
	Resolution Resolution `json:"resolution"`
	Bd         Tool       `json:"bd"`
	Bv         Tool       `json:"bv"`
	Counts     *Counts    `json:"counts,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// ListFilter narrows `bd list` and `bd ready`. Zero values mean "no filter".
type ListFilter struct {
	Status   string   `json:"status,omitempty"`
	Priority string   `json:"priority,omitempty"`
	Labels   []string `json:"labels,omitempty"`
	Assignee string   `json:"assignee,omitempty"`
	// Limit is the maximum number of issues: 0 keeps bd's own default and
	// a negative value means no limit.
	Limit int `json:"limit,omitempty"`
	// All includes closed issues, which `bd list` hides by default.
	All bool `json:"all,omitempty"`
}

// CreateSpec describes a new issue.
type CreateSpec struct {
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	// Deps uses bd's syntax: "id" or "type:id".
	Deps []string `json:"deps,omitempty"`
}

// UpdateSpec changes an issue. A nil field is left alone.
type UpdateSpec struct {
	Status      *string `json:"status,omitempty"`
	Priority    *string `json:"priority,omitempty"`
	Assignee    *string `json:"assignee,omitempty"`
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
}

// Empty reports whether the spec would change nothing.
func (u UpdateSpec) Empty() bool {
	return u.Status == nil && u.Priority == nil && u.Assignee == nil &&
		u.Title == nil && u.Description == nil
}
