package beads

// Result is what a beads operation answers, daemon to client. Every result
// names what it resolved — the project and the beads directory — so a caller
// that drives several projects can always see which one answered.
type Result struct {
	// Project is the project handle, empty for a bare repository.
	Project     string `json:"project"`
	ProjectName string `json:"project_name,omitempty"`
	Repo        string `json:"repo,omitempty"`
	// BeadsDir is the workspace the operation ran in; for a listing over
	// several workspaces it is the primary one.
	BeadsDir string `json:"beads_dir"`
	// BeadsDirs lists every workspace that contributed, when several did.
	BeadsDirs []string `json:"beads_dirs,omitempty"`
	Prefix    string   `json:"prefix,omitempty"`
	State     State    `json:"state"`
	// Workspaces is the resolved set; for a single-issue operation it
	// holds just the workspace used.
	Workspaces []Workspace `json:"workspaces,omitempty"`

	Issues  []Issue  `json:"issues,omitempty"`
	Issue   *Issue   `json:"issue,omitempty"`
	Comment *Comment `json:"comment,omitempty"`
}

// NewResult builds a Result for an operation over res. used names the one
// workspace an operation ran in; with none, the result covers them all.
func NewResult(res *Resolution, used ...Workspace) *Result {
	workspaces := res.Workspaces
	if len(used) > 0 {
		workspaces = used
	}
	out := &Result{
		Project: res.Project, ProjectName: res.ProjectName, Repo: res.Repo,
		State: res.State, Workspaces: workspaces,
	}
	if len(workspaces) > 0 {
		out.BeadsDir, out.Prefix = workspaces[0].BeadsDir, workspaces[0].Prefix
	}
	if len(workspaces) > 1 {
		for _, w := range workspaces {
			out.BeadsDirs = append(out.BeadsDirs, w.BeadsDir)
		}
	}
	return out
}

// InitResult is the answer to `singl beads init`: the plan, and, when it
// ran, what bd printed and the state afterwards.
type InitResult struct {
	Project     string   `json:"project"`
	ProjectName string   `json:"project_name,omitempty"`
	BeadsDir    string   `json:"beads_dir"`
	Plan        InitPlan `json:"plan"`
	Ran         bool     `json:"ran"`
	Output      string   `json:"output,omitempty"`
	State       State    `json:"state"`
	Prefix      string   `json:"prefix,omitempty"`
}
