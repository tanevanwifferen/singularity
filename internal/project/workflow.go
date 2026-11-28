package project

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gitlab.com/tanevanwifferen1/singularity/internal/git"
)

// WorkflowState represents the current phase of a feature workflow
type WorkflowState int

const (
	WorkflowInitializing WorkflowState = iota
	WorkflowActive
	WorkflowPushingAll
	WorkflowCreatingMRs
	WorkflowCleaningUp
	WorkflowDone
)

// String returns a human-readable name for the workflow state
func (s WorkflowState) String() string {
	switch s {
	case WorkflowInitializing:
		return "initializing"
	case WorkflowActive:
		return "active"
	case WorkflowPushingAll:
		return "pushing"
	case WorkflowCreatingMRs:
		return "creating_mrs"
	case WorkflowCleaningUp:
		return "cleaning_up"
	case WorkflowDone:
		return "done"
	default:
		return "unknown"
	}
}

// WorkflowRepo tracks worktree and CI state for a single repo within a workflow
type WorkflowRepo struct {
	RepoName        string `json:"repo_name"`
	OriginalPath    string `json:"original_path"`
	WorktreePath    string `json:"worktree_path"`
	LayoutPath      string `json:"layout_path,omitempty"` // repo's path relative to the project root
	DefaultBranch   string `json:"default_branch"`
	WorktreeCreated bool   `json:"worktree_created"`
	Pushed          bool   `json:"pushed"`
	MRURL           string `json:"mr_url,omitempty"`
	MRTitle         string `json:"mr_title,omitempty"`
	Error           string `json:"error,omitempty"`

	// BaseRef/BaseCommit record what a freshly cut branch started from, so
	// an orchestrator can verify the base. Empty when the branch or worktree
	// already existed and was adopted. Warning is set when the base could
	// not be refreshed from the remote (the local ref was used instead).
	BaseRef    string `json:"base_ref,omitempty"`
	BaseCommit string `json:"base_commit,omitempty"`
	Warning    string `json:"warning,omitempty"`

	// Runtime branch status (not persisted)
	AheadDefault  int  `json:"-"`
	BehindDefault int  `json:"-"`
	AheadRemote   int  `json:"-"`
	BehindRemote  int  `json:"-"`
	HasRemote     bool `json:"-"`
}

// FeatureWorkflow orchestrates a cross-repo feature branch lifecycle
type FeatureWorkflow struct {
	BranchName string                   `json:"branch_name"`
	BaseDir    string                   `json:"base_dir"`
	Repos      map[string]*WorkflowRepo `json:"repos"`
	State      WorkflowState            `json:"state"`
	CreatedAt  time.Time                `json:"created_at"`
	Error      string                   `json:"error,omitempty"`
	AgentID    string                   `json:"agent_id,omitempty"`
	JiraURL    string                   `json:"jira_url,omitempty"`
	// Base is where new branches are cut from: BaseLocal, or empty for
	// origin. It is kept so that a repo added later starts the same way.
	Base string `json:"base,omitempty"`

	project *Project
	mu      sync.RWMutex
}

// WorkflowStatus is a snapshot summary of the workflow
type WorkflowStatus struct {
	BranchName       string        `json:"branch_name"`
	State            WorkflowState `json:"state"`
	TotalRepos       int           `json:"total_repos"`
	WorktreesCreated int           `json:"worktrees_created"`
	Pushed           int           `json:"pushed"`
	MRsCreated       int           `json:"mrs_created"`
	Errors           int           `json:"errors"`
	Error            string        `json:"error,omitempty"`
	AgentID          string        `json:"agent_id,omitempty"`
	HasAgent         bool          `json:"has_agent"`
}

// countRepoErrors returns the number of repos that have a non-empty error string.
// Callers must hold fw.mu or operate on a stable snapshot.
func countRepoErrors(repos map[string]*WorkflowRepo) int {
	count := 0
	for _, wr := range repos {
		if wr.Error != "" {
			count++
		}
	}
	return count
}

// sanitizeBranchForPath replaces characters that are problematic in filesystem paths
func sanitizeBranchForPath(branch string) string {
	return strings.ReplaceAll(branch, "/", "-")
}

// defaultBranchOrMain returns branch, falling back to "main" when it is empty
// (e.g. a repo whose default branch was never recorded).
func defaultBranchOrMain(branch string) string {
	if branch == "" {
		return "main"
	}
	return branch
}

// resolveDefaultBranch returns wr's configured default branch, falling back to
// "main" when it hasn't been set.
func resolveDefaultBranch(wr *WorkflowRepo) string {
	return defaultBranchOrMain(wr.DefaultBranch)
}

// forEachRepo runs fn concurrently for every repo in repos, waiting for all
// goroutines to finish before returning. fn is responsible for any
// synchronization it needs when mutating shared state (e.g. locking fw.mu, or
// a dedicated result-collection mutex) — this only extracts the common
// spawn/wait skeleton, not the per-repo business logic.
func forEachRepo(repos []*WorkflowRepo, fn func(wr *WorkflowRepo)) {
	var wg sync.WaitGroup
	for _, wr := range repos {
		wg.Add(1)
		go func(wr *WorkflowRepo) {
			defer wg.Done()
			fn(wr)
		}(wr)
	}
	wg.Wait()
}

// worktreeDepth is the number of path components of wr's worktree path. A
// worktree nested inside another repo's worktree always has a strictly greater
// depth than its ancestor.
func worktreeDepth(wr *WorkflowRepo) int {
	return len(strings.Split(filepath.Clean(wr.WorktreePath), string(filepath.Separator)))
}

// forEachRepoByDepth runs fn like forEachRepo, but in levels ordered by
// worktree path depth: all repos of one depth run concurrently, and a level
// starts only after the previous one finished. With deepestFirst false parents
// are handled before the repos nested inside them (creation); with true,
// children go before their parents (removal). Flat layouts form one level.
func forEachRepoByDepth(repos []*WorkflowRepo, deepestFirst bool, fn func(wr *WorkflowRepo)) {
	levels := map[int][]*WorkflowRepo{}
	depths := make([]int, 0)
	for _, wr := range repos {
		d := worktreeDepth(wr)
		if _, ok := levels[d]; !ok {
			depths = append(depths, d)
		}
		levels[d] = append(levels[d], wr)
	}
	sort.Ints(depths)
	if deepestFirst {
		for i, j := 0, len(depths)-1; i < j; i, j = i+1, j-1 {
			depths[i], depths[j] = depths[j], depths[i]
		}
	}
	for _, d := range depths {
		forEachRepo(levels[d], fn)
	}
}

// SlugifyForPath converts a project name/key into a shell-friendly directory
// name: lowercase, every run of non-alphanumeric characters collapsed to a
// single '-', leading/trailing dashes trimmed. "PBD Development" → "pbd-development".
func SlugifyForPath(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// DefaultWorkflowBaseDir returns the default base directory for a project's
// workflow worktrees: ~/.worktrees/<slug>, with the project name slugified so
// paths never contain spaces or other shell-hostile characters. If a legacy
// directory named after the raw project name already exists (created before
// slugging), it is reused so existing workflows keep resolving.
//
// Beneath it, worktrees live at <base>/<branch>/<repo layout path>, where the
// layout path mirrors where the repo sits under the project root (so nested
// repos like pdflibrary/librarian keep their tree).
func DefaultWorkflowBaseDir(projectName string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/tmp"
	}
	slugDir := filepath.Join(home, ".worktrees", SlugifyForPath(projectName))
	legacyDir := filepath.Join(home, ".worktrees", projectName)
	if legacyDir != slugDir {
		if st, err := os.Stat(legacyDir); err == nil && st.IsDir() {
			return legacyDir
		}
	}
	return slugDir
}

// NewFeatureWorkflow creates a workflow that tracks a feature branch across all repos in a project
func NewFeatureWorkflow(proj *Project, branchName, baseDir string) *FeatureWorkflow {
	proj.mu.RLock()
	defer proj.mu.RUnlock()

	sanitized := sanitizeBranchForPath(branchName)
	repos := make(map[string]*WorkflowRepo, len(proj.Repos))
	root := commonRepoRoot(proj.Repos)

	// Mirror the original tree: each worktree lands at the same path relative
	// to the workflow dir as the repo has relative to the project root, so the
	// workflow dir is a drop-in copy of the project an agent can start in.
	for _, r := range proj.Repos {
		layout := repoLayoutPath(root, r.Path, r.Name)
		repos[r.Name] = &WorkflowRepo{
			RepoName:      r.Name,
			OriginalPath:  r.Path,
			WorktreePath:  filepath.Join(baseDir, sanitized, layout),
			LayoutPath:    layout,
			DefaultBranch: r.DefaultBranch,
		}
	}

	return &FeatureWorkflow{
		BranchName: branchName,
		BaseDir:    baseDir,
		Repos:      repos,
		State:      WorkflowInitializing,
		CreatedAt:  time.Now(),
		project:    proj,
	}
}

// SyncRepos reconciles fw's tracked repos with proj's current repo list so
// the workflow's worktrees match the project after subrepos were added,
// removed or moved. It is idempotent and meant to be re-run until clean:
//
//   - a repo in proj that fw doesn't track gets a worktree on a new branch
//     (refused if the branch already exists there, as in a create), and a
//     tracked repo without a working worktree (earlier create failed) gets
//     one on the branch the workflow already owns there;
//   - a repo fw tracks that is no longer in proj has its worktree removed
//     and its local feature branch deleted, then is dropped from tracking.
//     The remote branch is never touched, a worktree with uncommitted
//     changes is never removed (the repo stays tracked with an Error
//     explaining why), and a local branch that isn't fully merged is kept
//     rather than force-deleted. If the original repo itself is gone from
//     disk, git can no longer manage the worktree: the orphaned worktree
//     directory is deleted directly and the entry dropped;
//   - a repo in both whose path changed (moved on disk) has its
//     OriginalPath updated and the worktree link repaired.
//
// stop, if non-nil, is called with a worktree path before that worktree is
// removed so the caller can end agents working inside it; an error from it
// keeps the repo tracked with that error and skips the removal.
//
// Per-repo failures are recorded on the affected WorkflowRepo's Error field
// rather than aborting the sync. Returns whether anything changed (tracked
// set, paths, worktrees, or errors), so callers know to persist fw.
func (fw *FeatureWorkflow) SyncRepos(proj *Project, stop func(worktreePath string) error) (changed bool) {
	proj.mu.RLock()
	current := make(map[string]*Repo, len(proj.Repos))
	for _, r := range proj.Repos {
		current[r.Name] = r
	}
	root := commonRepoRoot(proj.Repos)
	proj.mu.RUnlock()

	fw.mu.Lock()
	sanitized := sanitizeBranchForPath(fw.BranchName)
	var toCreate, toRemove, toRepair []*WorkflowRepo
	fresh := map[*WorkflowRepo]bool{} // entries new to the workflow
	for name, r := range current {
		wr, ok := fw.Repos[name]
		if !ok {
			layout := repoLayoutPath(root, r.Path, r.Name)
			wr = &WorkflowRepo{
				RepoName:      r.Name,
				OriginalPath:  r.Path,
				WorktreePath:  filepath.Join(fw.BaseDir, sanitized, layout),
				LayoutPath:    layout,
				DefaultBranch: r.DefaultBranch,
			}
			fw.Repos[name] = wr
			fresh[wr] = true
			changed = true
		}
		if wr.OriginalPath != r.Path {
			wr.OriginalPath = r.Path
			changed = true
			if wr.WorktreeCreated {
				toRepair = append(toRepair, wr)
			}
		}
		if !wr.WorktreeCreated {
			toCreate = append(toCreate, wr)
		}
	}
	for name, wr := range fw.Repos {
		if _, ok := current[name]; !ok {
			toRemove = append(toRemove, wr)
		}
	}
	fw.mu.Unlock()

	setResult := func(wr *WorkflowRepo, errMsg string) {
		fw.mu.Lock()
		defer fw.mu.Unlock()
		if wr.Error != errMsg {
			wr.Error = errMsg
			changed = true
		}
	}

	forEachRepo(toRepair, func(wr *WorkflowRepo) {
		if err := git.RepairWorktree(wr.OriginalPath, wr.WorktreePath); err != nil {
			setResult(wr, fmt.Sprintf("repair worktree after repo moved: %v", err))
		}
	})

	forEachRepoByDepth(toCreate, false, func(wr *WorkflowRepo) {
		create := reattachWorktree
		if fresh[wr] {
			create = ensureWorktree // a repo new to the workflow must get a new branch
		}
		res, err := create(wr.OriginalPath, wr.WorktreePath, fw.BranchName, wr.DefaultBranch, fw.Base)
		if err != nil {
			setResult(wr, fmt.Sprintf("create worktree: %v", err))
			return
		}
		fw.mu.Lock()
		wr.WorktreePath = res.Path
		res.applyTo(wr)
		wr.WorktreeCreated = true
		wr.Error = ""
		changed = true
		fw.mu.Unlock()
	})

	forEachRepoByDepth(toRemove, true, func(wr *WorkflowRepo) {
		if err := fw.retireRepo(wr, stop); err != nil {
			setResult(wr, err.Error())
			return
		}
		fw.mu.Lock()
		delete(fw.Repos, wr.RepoName)
		changed = true
		fw.mu.Unlock()
	})

	fw.SetProject(proj)
	return changed
}

// retireRepo removes wr's worktree and local feature branch for a repo that
// left the project. See SyncRepos for the safety rules. Returns an error
// when the repo must stay tracked for a later retry.
func (fw *FeatureWorkflow) retireRepo(wr *WorkflowRepo, stop func(string) error) error {
	fw.mu.RLock()
	created, worktree, original, branch := wr.WorktreeCreated, wr.WorktreePath, wr.OriginalPath, fw.BranchName
	fw.mu.RUnlock()
	if !created {
		return nil
	}

	_, worktreeErr := os.Stat(worktree)
	worktreeExists := worktreeErr == nil

	if worktreeExists && stop != nil {
		if err := stop(worktree); err != nil {
			return fmt.Errorf("stop agents in worktree: %w", err)
		}
	}

	// The repo that owns the worktree: git's own view wins over the
	// recorded OriginalPath, so a repo that moved (and had its worktree
	// repaired) is still handled through git rather than mistaken for gone.
	repo := original
	if !worktreeExists {
		if definitelyGone(original) {
			return nil // repo and worktree both gone: nothing left to clean
		}
		// Directory deleted by hand: drop git's stale bookkeeping so the
		// branch below can be deleted.
		_ = git.PruneWorktrees(original)
	} else {
		resolved, err := git.MainRepoOf(worktree)
		switch {
		case err == nil:
			repo = resolved
		case definitelyGone(original):
			// The main repo is gone, so git can no longer manage (or even
			// read) this worktree; its branch went with the repo. Delete
			// the orphaned directory ourselves.
			if err := os.RemoveAll(worktree); err != nil {
				return fmt.Errorf("remove orphaned worktree (original repo %s is gone): %w", original, err)
			}
			return nil
		default:
			return fmt.Errorf("worktree %s is unreadable by git (run `git -C %s worktree repair %s`): %w", worktree, original, worktree, err)
		}
		dirty, err := git.IsDirty(worktree)
		if err != nil {
			return fmt.Errorf("check worktree for uncommitted changes: %w", err)
		}
		if dirty {
			return fmt.Errorf("worktree %s has uncommitted changes; commit or stash them (or remove it with `singl workflows remove`) and rerun", worktree)
		}
		if err := git.RemoveWorktree(repo, worktree, false); err != nil {
			return fmt.Errorf("remove worktree: %w", err)
		}
	}

	// Non-forced: a branch with commits not merged into HEAD is left alone so
	// nothing unpushed is lost. The remote branch is deliberately untouched.
	if git.BranchExists(repo, branch) {
		_ = git.DeleteBranch(repo, branch, false)
	}
	return nil
}

// baseFetchTimeout bounds the per-repo fetch of the default branch, so an
// unreachable remote cannot stall a workflow create for minutes.
const baseFetchTimeout = 30 * time.Second

// worktreeResult is what ensureWorktree and reattachWorktree report for one repo.
type worktreeResult struct {
	Path string
	// BaseRef and BaseCommit describe the start point of a branch cut by
	// this call; empty when an existing branch or worktree was reattached.
	BaseRef    string
	BaseCommit string
	// Warning is non-empty when the base could not be refreshed from the remote.
	Warning string
}

// applyTo records the result's base and warning on wr. A reattached branch
// keeps the base recorded when it was cut. Callers hold fw.mu.
func (r worktreeResult) applyTo(wr *WorkflowRepo) {
	if r.BaseRef != "" {
		wr.BaseRef, wr.BaseCommit = r.BaseRef, r.BaseCommit
	}
	if r.Warning != "" {
		wr.Warning = r.Warning
	}
}

// ensureWorktree creates a worktree of repoPath at worktreePath on a brand-new
// branch cut from the freshly fetched origin/<default>, or, with base
// BaseLocal, from the local default branch. It never adopts: if
// the branch already exists (locally, on origin, or as the default branch) or
// is already checked out in a worktree, it refuses with a *BranchExistsError,
// because a workflow force-deletes its branch on removal and so may only own
// a branch it created itself.
//
// Callers hold no lock.
func ensureWorktree(repoPath, worktreePath, branch, defaultBranch, base string) (worktreeResult, error) {
	if where := branchConflict(repoPath, defaultBranch, branch); where != "" {
		return worktreeResult{}, &BranchExistsError{Branch: branch, Repos: []string{fmt.Sprintf("%s (%s)", repoPath, where)}}
	}

	defaultBranch = defaultBranchOrMain(defaultBranch)

	// Nested layouts (pdflibrary/librarian) need the intermediate dirs; git
	// creates the leaf itself.
	if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
		return worktreeResult{}, fmt.Errorf("create worktree parent: %w", err)
	}

	// Refresh origin/<default> first so the branch does not start from a
	// stale remote-tracking ref. A fetch failure (offline, auth) falls back
	// to the local ref with a warning. A repo without an origin remote is
	// local-only and has nothing to fetch.
	var res worktreeResult
	if git.HasRemote(repoPath, "origin") {
		if err := git.FetchBranch(repoPath, "origin", defaultBranch, baseFetchTimeout); err != nil {
			res.Warning = fmt.Sprintf("could not fetch origin/%s, branch cut from the local ref which may be stale: %v", defaultBranch, err)
			log.Printf("workflow: %s: %s", repoPath, res.Warning)
		}
	}

	// Prefer origin/<default> so the worktree starts from the remote tip;
	// fall back to the local default branch when there is no remote-tracking
	// ref (never fetched, or a local-only repo).
	startPoint := "origin/" + defaultBranch
	baseRef := ""
	switch {
	case base == BaseLocal:
		startPoint, res.Warning = localStart(repoPath, defaultBranch, res.Warning)
		baseRef = defaultBranch
	case !git.RefExists(repoPath, startPoint):
		if git.RefExists(repoPath, defaultBranch) {
			startPoint = defaultBranch
		} else {
			startPoint = "" // let git use HEAD
		}
	}
	if baseRef == "" {
		baseRef = startPoint
	}
	if err := git.CreateWorktree(repoPath, worktreePath, branch, true, startPoint); err != nil {
		dropOrphanBranch(repoPath, branch, startPoint)
		return worktreeResult{}, err
	}
	res.Path = worktreePath
	res.BaseRef = baseRef
	if baseRef == "" {
		res.BaseRef = "HEAD"
	}
	if commit, err := git.GetHEAD(worktreePath); err == nil {
		res.BaseCommit = commit
	}
	return res, nil
}

// CreateAllWorktrees creates worktrees for all repos in the project — the
// workflow is per project, so every repo always gets its own worktree on the
// same branch. Repos at the same nesting depth are created concurrently; a
// repo whose worktree contains others is created before them. Each repo's
// error is tracked independently.
//
// The branch must be new: before anything is created every repo is checked
// and, if the branch exists in any of them (locally or on origin), the whole
// create is refused with a *BranchExistsError — no worktree or directory is
// made and fw is left untouched. Nothing is ever adopted, since removing the
// workflow deletes its branch.
func (fw *FeatureWorkflow) CreateAllWorktrees() error {
	if err := fw.CheckBranchAvailable(); err != nil {
		return err
	}

	fw.mu.Lock()
	fw.State = WorkflowInitializing
	fw.mu.Unlock()

	repos := make([]*WorkflowRepo, 0, len(fw.Repos))
	for _, wr := range fw.Repos {
		repos = append(repos, wr)
	}
	forEachRepoByDepth(repos, false, func(wr *WorkflowRepo) {
		res, err := ensureWorktree(wr.OriginalPath, wr.WorktreePath, fw.BranchName, wr.DefaultBranch, fw.Base)

		fw.mu.Lock()
		defer fw.mu.Unlock()
		if err != nil {
			wr.Error = fmt.Sprintf("create worktree: %v", err)
		} else {
			wr.WorktreePath = res.Path
			res.applyTo(wr)
			wr.WorktreeCreated = true
			wr.Error = ""
		}
	})

	fw.mu.Lock()
	defer fw.mu.Unlock()

	// Check if any repo had errors
	errCount := countRepoErrors(fw.Repos)

	if errCount == len(fw.Repos) {
		fw.Error = "all worktree creations failed"
		return fmt.Errorf("all %d worktree creations failed", errCount)
	}

	fw.State = WorkflowActive
	if errCount > 0 {
		return fmt.Errorf("%d of %d worktree creations failed", errCount, len(fw.Repos))
	}
	return nil
}

// RemoveAllWorktrees removes worktrees for all repos, deepest first so a parent worktree is
// never removed while child worktrees still live inside it.
// Missing or already-removed worktrees are handled gracefully.
func (fw *FeatureWorkflow) RemoveAllWorktrees() error {
	fw.mu.Lock()
	fw.State = WorkflowCleaningUp
	fw.mu.Unlock()

	repos := make([]*WorkflowRepo, 0, len(fw.Repos))
	for _, wr := range fw.Repos {
		if wr.WorktreeCreated {
			repos = append(repos, wr)
		}
	}
	forEachRepoByDepth(repos, true, func(wr *WorkflowRepo) {
		err := git.RemoveWorktree(wr.OriginalPath, wr.WorktreePath, true)

		fw.mu.Lock()
		defer fw.mu.Unlock()
		if err != nil {
			// Not fatal -- worktree may already be gone
			wr.Error = fmt.Sprintf("remove worktree: %v", err)
		} else {
			wr.WorktreeCreated = false
			wr.Error = ""
		}

		// Delete the remote branch before the local one (tracking info needed to find remote)
		if delErr := git.DeleteRemoteBranch(wr.OriginalPath, "origin", fw.BranchName); delErr != nil {
			// Not fatal
			if wr.Error == "" {
				wr.Error = fmt.Sprintf("delete remote branch: %v", delErr)
			}
		}

		// Delete the local branch (force in case it's unmerged)
		if delErr := git.DeleteBranch(wr.OriginalPath, fw.BranchName, true); delErr != nil {
			// Not fatal -- branch may not exist or may be checked out
			if wr.Error == "" {
				wr.Error = fmt.Sprintf("delete branch: %v", delErr)
			}
		}
	})

	fw.removeWorkflowDirs()

	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.State = WorkflowDone
	return nil
}

// removeWorkflowDirs removes the workflow directory
// (baseDir/sanitized-branch/) once the repo worktrees inside it are gone,
// along with any intermediate dirs a nested layout created. os.Remove only
// succeeds on empty directories, so a worktree that failed to remove and left
// files behind is left alone.
func (fw *FeatureWorkflow) removeWorkflowDirs() {
	workflowDir := filepath.Join(fw.BaseDir, sanitizeBranchForPath(fw.BranchName))
	fw.mu.RLock()
	for _, wr := range fw.Repos {
		removeEmptyParents(wr.WorktreePath, workflowDir)
	}
	fw.mu.RUnlock()
	os.Remove(workflowDir)
}

// removeEmptyParents removes the (empty) directories between path and stop,
// walking upward and stopping at the first non-empty one. stop itself is
// not removed.
func removeEmptyParents(path, stop string) {
	stop = filepath.Clean(stop)
	for dir := filepath.Dir(filepath.Clean(path)); dir != stop; dir = filepath.Dir(dir) {
		if !strings.HasPrefix(dir, stop+string(filepath.Separator)) {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
	}
}

// HasOpenMRs returns true if any repo in this workflow has an MR URL set,
// indicating there may be an open merge request that hasn't been merged yet.
func (fw *FeatureWorkflow) HasOpenMRs() bool {
	fw.mu.RLock()
	defer fw.mu.RUnlock()
	for _, wr := range fw.Repos {
		if wr.MRURL != "" {
			return true
		}
	}
	return false
}

// HasUnmergedBranches returns true if any repo's branch has commits ahead of
// the default branch. Uses the runtime AheadDefault field populated by RefreshBranchStatuses.
func (fw *FeatureWorkflow) HasUnmergedBranches() bool {
	fw.mu.RLock()
	defer fw.mu.RUnlock()
	for _, wr := range fw.Repos {
		if wr.AheadDefault > 0 {
			return true
		}
	}
	return false
}

// ReposNeedingPush returns the names of repos that have commits to push.
// Uses the same logic as PushAll to determine eligibility.
func (fw *FeatureWorkflow) ReposNeedingPush() []string {
	fw.mu.RLock()
	repos := make([]*WorkflowRepo, 0, len(fw.Repos))
	names := make(map[*WorkflowRepo]string, len(fw.Repos))
	for name, wr := range fw.Repos {
		if wr.WorktreeCreated {
			repos = append(repos, wr)
			names[wr] = name
		}
	}
	fw.mu.RUnlock()

	var mu sync.Mutex
	var result []string
	forEachRepo(repos, func(wr *WorkflowRepo) {
		name := names[wr]
		status, err := git.GetUpstreamStatus(wr.WorktreePath)
		if err != nil {
			// Include on error so PushAll can surface the error
			mu.Lock()
			result = append(result, name)
			mu.Unlock()
			return
		}
		if status.Upstream != "" {
			if status.Ahead > 0 {
				mu.Lock()
				result = append(result, name)
				mu.Unlock()
			}
		} else {
			base := resolveDefaultBranch(wr)
			ahead, _, cmpErr := git.CompareBranchesSimple(wr.WorktreePath, base, "HEAD")
			if cmpErr == nil && ahead > 0 {
				mu.Lock()
				result = append(result, name)
				mu.Unlock()
			}
		}
	})
	return result
}

// PushAll pushes all repos that have worktrees concurrently.
// Repos without an upstream get one set automatically via SetUpstreamAndPush.
// When force is true, --force-with-lease is used for repos that already have an upstream.
func (fw *FeatureWorkflow) PushAll(force bool) error {
	fw.mu.Lock()
	fw.State = WorkflowPushingAll
	fw.mu.Unlock()

	repos := make([]*WorkflowRepo, 0, len(fw.Repos))
	for _, wr := range fw.Repos {
		if wr.WorktreeCreated {
			repos = append(repos, wr)
		}
	}
	forEachRepo(repos, func(wr *WorkflowRepo) {
		// Check upstream status to decide push strategy
		status, err := git.GetUpstreamStatus(wr.WorktreePath)
		if err != nil {
			fw.mu.Lock()
			wr.Error = fmt.Sprintf("push: upstream check: %v", err)
			fw.mu.Unlock()
			return
		}

		base := resolveDefaultBranch(wr)

		// Treat upstream as absent if it points to the default branch — this
		// happens when a worktree was created from origin/<default> and git
		// auto-set the tracking branch.  In that case we must push the feature
		// branch to its own remote ref, not to the default branch.
		upstreamIsDefault := status.Upstream == "origin/"+base
		if status.Upstream != "" && !upstreamIsDefault {
			// Has a proper feature-branch upstream: only push if ahead (or force)
			if status.Ahead == 0 && !force {
				return // nothing to push
			}
			_, err = git.Push(wr.WorktreePath, force)
		} else {
			// No upstream (or upstream is just the default branch): check
			// commits vs default and push to a new remote feature branch.
			ahead, _, cmpErr := git.CompareBranchesSimple(wr.WorktreePath, base, "HEAD")
			if cmpErr != nil || ahead == 0 {
				return // nothing to push
			}
			_, err = git.SetUpstreamAndPush(wr.WorktreePath, "origin")
		}

		fw.mu.Lock()
		defer fw.mu.Unlock()
		if err != nil {
			wr.Error = fmt.Sprintf("push: %v", err)
		} else {
			wr.Pushed = true
		}
	})

	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.State = WorkflowActive

	errCount := countRepoErrors(fw.Repos)
	if errCount > 0 {
		return fmt.Errorf("%d of %d pushes failed", errCount, len(fw.Repos))
	}
	return nil
}

// MRCreateFunc creates one merge request for the branch checked out in repoPath.
type MRCreateFunc func(repoPath string, provider git.RemoteProvider, baseBranch string) (*git.MRResult, error)

// CreateAllMRs creates merge requests sequentially (to respect API rate limits).
// It detects the remote provider per repo and calls the appropriate CLI.
//
// create performs the actual MR creation. The TUI passes the daemon-backed
// MRService.CreateCLI here: title/description generation needs the one-shot
// backend, which only the daemon process installs. nil runs it in-process.
func (fw *FeatureWorkflow) CreateAllMRs(create MRCreateFunc) error {
	if create == nil {
		create = git.CreateMergeRequestCLI
	}

	fw.mu.Lock()
	fw.State = WorkflowCreatingMRs
	fw.mu.Unlock()

	for _, wr := range fw.Repos {
		if !wr.Pushed {
			continue
		}

		provider := git.DetectRemoteProvider(wr.WorktreePath)
		if provider == git.ProviderUnknown {
			// Fall back to detecting from the original repo path
			provider = git.DetectRemoteProvider(wr.OriginalPath)
		}

		base := resolveDefaultBranch(wr)
		result, err := create(wr.WorktreePath, provider, base)

		fw.mu.Lock()
		if err != nil {
			wr.Error = fmt.Sprintf("create MR: %v", err)
		} else {
			wr.MRURL = result.URL
			if result.Content != nil {
				wr.MRTitle = result.Content.Title
			}
		}
		fw.mu.Unlock()
	}

	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.State = WorkflowActive

	errCount := countRepoErrors(fw.Repos)
	if errCount > 0 {
		return fmt.Errorf("%d MR creations failed", errCount)
	}
	return nil
}

// Status returns a snapshot summary of the workflow
func (fw *FeatureWorkflow) Status() *WorkflowStatus {
	fw.mu.RLock()
	defer fw.mu.RUnlock()

	s := &WorkflowStatus{
		BranchName: fw.BranchName,
		State:      fw.State,
		TotalRepos: len(fw.Repos),
		Error:      fw.Error,
		AgentID:    fw.AgentID,
		HasAgent:   fw.AgentID != "",
	}

	for _, wr := range fw.Repos {
		if wr.WorktreeCreated {
			s.WorktreesCreated++
		}
		if wr.Pushed {
			s.Pushed++
		}
		if wr.MRURL != "" {
			s.MRsCreated++
		}
		if wr.Error != "" {
			s.Errors++
		}
	}

	return s
}

// RefreshBranchStatuses updates the runtime ahead/behind counts for all repos concurrently.
// It compares the feature branch against the default branch and the remote tracking branch.
func (fw *FeatureWorkflow) RefreshBranchStatuses() {
	fw.mu.RLock()
	branchName := fw.BranchName
	repos := make([]*WorkflowRepo, 0, len(fw.Repos))
	for _, wr := range fw.Repos {
		repos = append(repos, wr)
	}
	fw.mu.RUnlock()

	var wg sync.WaitGroup
	for _, wr := range repos {
		wg.Add(1)
		go func(wr *WorkflowRepo) {
			defer wg.Done()

			repoPath := wr.OriginalPath

			defaultBranch := resolveDefaultBranch(wr)

			// Ahead/behind vs default branch
			aheadDef, behindDef, err := git.CompareBranchesSimple(repoPath, defaultBranch, branchName)

			// Ahead/behind vs remote tracking branch (origin/<branch>)
			remoteBranch := "origin/" + branchName
			aheadRem, behindRem, remErr := git.CompareBranchesSimple(repoPath, remoteBranch, branchName)

			fw.mu.Lock()
			if err == nil {
				wr.AheadDefault = aheadDef
				wr.BehindDefault = behindDef
			}
			if remErr == nil {
				wr.AheadRemote = aheadRem
				wr.BehindRemote = behindRem
				wr.HasRemote = true
			} else {
				wr.HasRemote = false
			}
			fw.mu.Unlock()
		}(wr)
	}
	wg.Wait()
}

// GetRepo returns the WorkflowRepo for a given repo name, or nil
func (fw *FeatureWorkflow) GetRepo(name string) *WorkflowRepo {
	fw.mu.RLock()
	defer fw.mu.RUnlock()
	return fw.Repos[name]
}

// SetWorkflowAgentID records which agent is working on this workflow
func (fw *FeatureWorkflow) SetWorkflowAgentID(agentID string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.AgentID = agentID
}

// GetWorkflowAgentID returns the agent ID for this workflow
func (fw *FeatureWorkflow) GetWorkflowAgentID() string {
	fw.mu.RLock()
	defer fw.mu.RUnlock()
	return fw.AgentID
}

// WorkflowDir returns the full path to this workflow's worktree directory
// (baseDir/sanitized-branch/), where all repo worktrees are subdirectories.
func (fw *FeatureWorkflow) WorkflowDir() string {
	fw.mu.RLock()
	defer fw.mu.RUnlock()
	return filepath.Join(fw.BaseDir, sanitizeBranchForPath(fw.BranchName))
}

// SetProject re-associates the workflow with a project (needed after loading from disk).
func (fw *FeatureWorkflow) SetProject(proj *Project) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.project = proj
}

// workflowStatePath returns the path to the workflow state file for a project.
func workflowStatePath(projectKey string) string {
	dir := filepath.Dir(GetDefaultConfigPath())
	return filepath.Join(dir, fmt.Sprintf("workflows-%s.json", projectKey))
}

// SaveWorkflows persists active workflows to disk.
func SaveWorkflows(projectKey string, workflows []*FeatureWorkflow) error {
	// Only save active workflows (not done/cleaning up)
	var toSave []*FeatureWorkflow
	for _, wf := range workflows {
		wf.mu.RLock()
		state := wf.State
		wf.mu.RUnlock()
		if state != WorkflowDone {
			toSave = append(toSave, wf)
		}
	}

	path := workflowStatePath(projectKey)

	if len(toSave) == 0 {
		// Remove the state file if no active workflows
		os.Remove(path)
		return nil
	}

	data, err := json.MarshalIndent(toSave, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal workflows: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	return os.WriteFile(path, data, 0644)
}

// DiscoverWorkflows scans existing worktrees across all project repos and groups
// them by branch name into FeatureWorkflow objects. This allows importing workflows
// that were created outside the app (e.g., manually via git worktree add).
// The skip map contains branch names of workflows already tracked, to avoid duplicates.
func DiscoverWorkflows(proj *Project, skip map[string]bool) ([]*FeatureWorkflow, error) {
	proj.mu.RLock()
	defer proj.mu.RUnlock()

	// branch -> repo name -> worktree info
	type repoWorktree struct {
		repoName      string
		originalPath  string
		worktreePath  string
		layoutPath    string
		defaultBranch string
	}
	byBranch := make(map[string][]repoWorktree)
	root := commonRepoRoot(proj.Repos)

	for _, r := range proj.Repos {
		worktrees, err := git.GetWorktrees(r.Path)
		if err != nil {
			continue // skip repos that fail
		}
		for _, wt := range worktrees {
			// Skip the main worktree (path == repo path) and bare/detached
			if wt.Path == r.Path || wt.Branch == "" {
				continue
			}
			// Skip default branches
			if wt.Branch == r.DefaultBranch {
				continue
			}
			// Skip already tracked workflows
			if skip[wt.Branch] {
				continue
			}
			byBranch[wt.Branch] = append(byBranch[wt.Branch], repoWorktree{
				repoName:      r.Name,
				originalPath:  r.Path,
				worktreePath:  wt.Path,
				layoutPath:    repoLayoutPath(root, r.Path, r.Name),
				defaultBranch: r.DefaultBranch,
			})
		}
	}

	var workflows []*FeatureWorkflow
	for branch, rws := range byBranch {
		repos := make(map[string]*WorkflowRepo, len(rws))
		// Infer base dir from the first worktree path
		var baseDir string
		for _, rw := range rws {
			repos[rw.repoName] = &WorkflowRepo{
				RepoName:        rw.repoName,
				OriginalPath:    rw.originalPath,
				WorktreePath:    rw.worktreePath,
				LayoutPath:      rw.layoutPath,
				DefaultBranch:   rw.defaultBranch,
				WorktreeCreated: true,
			}
			if baseDir == "" {
				// worktreePath is typically baseDir/sanitized-branch/<layout>,
				// where layout may be nested (pdflibrary/librarian). Strip the
				// layout when it matches; otherwise assume a flat layout.
				suffix := string(filepath.Separator) + filepath.Clean(rw.layoutPath)
				if strings.HasSuffix(rw.worktreePath, suffix) {
					baseDir = filepath.Dir(strings.TrimSuffix(rw.worktreePath, suffix))
				} else {
					baseDir = filepath.Dir(filepath.Dir(rw.worktreePath))
				}
			}
		}

		wf := &FeatureWorkflow{
			BranchName: branch,
			BaseDir:    baseDir,
			Repos:      repos,
			State:      WorkflowActive,
			CreatedAt:  time.Now(),
			project:    proj,
		}
		workflows = append(workflows, wf)
	}

	return workflows, nil
}

// LoadWorkflows loads persisted workflows from disk and re-associates them with the project.
func LoadWorkflows(projectKey string, proj *Project) ([]*FeatureWorkflow, error) {
	path := workflowStatePath(projectKey)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read workflows: %w", err)
	}

	var workflows []*FeatureWorkflow
	if err := json.Unmarshal(data, &workflows); err != nil {
		return nil, fmt.Errorf("unmarshal workflows: %w", err)
	}

	for _, wf := range workflows {
		wf.SetProject(proj)
	}

	return workflows, nil
}

// RepoMergeStatus describes whether a single repo of the workflow can have its
// feature branch merged into its local default branch, and why not if it can't.
type RepoMergeStatus struct {
	RepoName      string `json:"repo_name"`
	DefaultBranch string `json:"default_branch"`
	Ahead         int    `json:"ahead"`
	Eligible      bool   `json:"eligible"`
	Reason        string `json:"reason,omitempty"`
}

// RepoMergeResult is the outcome of merging one repo's feature branch into its
// local default branch.
type RepoMergeResult struct {
	RepoName    string   `json:"repo_name"`
	Merged      bool     `json:"merged"`
	FastForward bool     `json:"fast_forward"`
	Skipped     bool     `json:"skipped"`
	Reason      string   `json:"reason,omitempty"`
	Conflicts   []string `json:"conflicts,omitempty"`
}

// repoSnapshot returns a stable, name-sorted copy of the repo pointers so the
// merge helpers can work without holding fw.mu across git calls.
func (fw *FeatureWorkflow) repoSnapshot() []*WorkflowRepo {
	fw.mu.RLock()
	defer fw.mu.RUnlock()
	names := make([]string, 0, len(fw.Repos))
	for name := range fw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	repos := make([]*WorkflowRepo, 0, len(names))
	for _, name := range names {
		repos = append(repos, fw.Repos[name])
	}
	return repos
}

// mergeStatusFor computes merge eligibility for one repo. The merge happens in
// the repo's original checkout (OriginalPath), which must already be on the
// default branch and clean — we never move someone's HEAD or stash for them.
func (fw *FeatureWorkflow) mergeStatusFor(wr *WorkflowRepo, branch string) RepoMergeStatus {
	base := resolveDefaultBranch(wr)
	st := RepoMergeStatus{RepoName: wr.RepoName, DefaultBranch: base}

	if !wr.WorktreeCreated {
		st.Reason = "no worktree"
		return st
	}
	if !git.BranchExists(wr.OriginalPath, branch) {
		st.Reason = fmt.Sprintf("branch %s not found", branch)
		return st
	}
	current, err := git.CurrentBranch(wr.OriginalPath)
	if err != nil {
		st.Reason = "detached HEAD in main checkout"
		return st
	}
	if current != base {
		st.Reason = fmt.Sprintf("main checkout is on %s, not %s", current, base)
		return st
	}
	if dirty, err := git.IsDirty(wr.OriginalPath); err != nil {
		st.Reason = fmt.Sprintf("status check: %v", err)
		return st
	} else if dirty {
		st.Reason = "main checkout has uncommitted changes"
		return st
	}
	ahead, _, err := git.CompareBranchesSimple(wr.OriginalPath, base, branch)
	if err != nil {
		st.Reason = fmt.Sprintf("compare: %v", err)
		return st
	}
	st.Ahead = ahead
	if ahead == 0 {
		st.Reason = "already merged"
		return st
	}
	st.Eligible = true
	return st
}

// MergeStatuses returns per-repo merge eligibility for the workflow branch,
// sorted by repo name. Used to build the confirmation prompt before merging.
func (fw *FeatureWorkflow) MergeStatuses() []RepoMergeStatus {
	branch := fw.BranchName
	repos := fw.repoSnapshot()
	statuses := make([]RepoMergeStatus, 0, len(repos))
	for _, wr := range repos {
		statuses = append(statuses, fw.mergeStatusFor(wr, branch))
	}
	return statuses
}

// MergeAllToDefault merges the workflow branch into each repo's local default
// branch, in the repo's original checkout. Repos that aren't eligible (see
// mergeStatusFor) are skipped with a reason instead of being forced.
//
// Runs sequentially so a conflict in one repo surfaces before the next repo is
// touched, and stops at the first conflict — leaving the conflicted repo in its
// merging state for the user to resolve (or `git merge --abort`).
func (fw *FeatureWorkflow) MergeAllToDefault(noFastForward bool) []RepoMergeResult {
	branch := fw.BranchName
	repos := fw.repoSnapshot()

	results := make([]RepoMergeResult, 0, len(repos))
	conflicted := false
	for _, wr := range repos {
		if conflicted {
			results = append(results, RepoMergeResult{
				RepoName: wr.RepoName, Skipped: true,
				Reason: "not attempted (earlier repo conflicted)",
			})
			continue
		}

		st := fw.mergeStatusFor(wr, branch)
		if !st.Eligible {
			results = append(results, RepoMergeResult{
				RepoName: wr.RepoName, Skipped: true, Reason: st.Reason,
			})
			continue
		}

		res, err := git.Merge(wr.OriginalPath, branch, git.MergeOptions{
			NoFastForward: noFastForward,
		})
		if err != nil {
			r := RepoMergeResult{RepoName: wr.RepoName, Reason: err.Error()}
			if res != nil && len(res.Conflicts) > 0 {
				r.Conflicts = res.Conflicts
				r.Reason = "merge conflict"
				conflicted = true
			}
			fw.mu.Lock()
			wr.Error = fmt.Sprintf("merge: %s", r.Reason)
			fw.mu.Unlock()
			results = append(results, r)
			continue
		}

		fw.mu.Lock()
		wr.Error = ""
		fw.mu.Unlock()
		results = append(results, RepoMergeResult{
			RepoName:    wr.RepoName,
			Merged:      true,
			FastForward: res != nil && res.FastForward,
		})
	}
	return results
}
