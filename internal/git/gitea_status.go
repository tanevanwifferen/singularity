package git

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Gitea pipeline status is read from the commit statuses of the branch head, not
// from the Actions run list: runs triggered by pull_request have no
// head_branch (their ref is refs/pull/<n>/head), so a branch filter never finds
// them. Commit statuses are keyed by SHA, cover every trigger, and include
// external CI that reports to Gitea.

const (
	// giteaStatusPageSize is Gitea's default MAX_RESPONSE_ITEMS.
	giteaStatusPageSize = 50
	// giteaStatusMaxPages bounds pagination against a misbehaving instance.
	giteaStatusMaxPages = 20
)

// giteaCommitStatus is one context of a commit's combined status. The state is
// in `status`: success, failure, error, warning, pending or skipped.
type giteaCommitStatus struct {
	ID        int64  `json:"id"`
	Status    string `json:"status"`
	Context   string `json:"context"`
	TargetURL string `json:"target_url"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// originTrackingSHA returns the commit of refs/remotes/origin/<branch>, or ""
// when there is none. Test seam.
var originTrackingSHA = func(repoPath, branch string) string {
	out, err := runGitCmd(repoPath, "rev-parse", "--verify", "--quiet",
		"refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// giteaBranchHead returns the SHA CI ran on for branch: the head the instance
// reports or, when it no longer has the branch (deleted after a merge), the
// origin tracking ref. The local branch is deliberately not consulted: a branch
// that was never pushed must not inherit the CI state of the commit it started
// from. An empty SHA with a nil error means neither knows the branch.
func giteaBranchHead(repoPath, branch string, gr *giteaRepo) (string, error) {
	var resp struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	path := fmt.Sprintf("/repos/%s/%s/branches/%s", gr.Owner, gr.Name, url.PathEscape(branch))
	if err := teaAPI(repoPath, gr, http.MethodGet, path, &resp); err != nil {
		var notFound *errGiteaNotFound
		if !errors.As(err, &notFound) {
			return "", err
		}
	}
	if resp.Commit.ID != "" {
		return resp.Commit.ID, nil
	}
	return originTrackingSHA(repoPath, branch), nil
}

// giteaCommitStatuses returns the latest status of every context on a commit.
// The combined endpoint is paginated and its own `state` and `total_count`
// describe only the returned page, so all pages are read. It stops at the first
// page that adds nothing, which holds even if the instance caps the page size
// below the requested one.
func giteaCommitStatuses(repoPath, sha string, gr *giteaRepo) ([]giteaCommitStatus, error) {
	var all []giteaCommitStatus
	seen := map[int64]bool{}
	for page := 1; page <= giteaStatusMaxPages; page++ {
		var resp struct {
			Statuses []giteaCommitStatus `json:"statuses"`
		}
		path := fmt.Sprintf("/repos/%s/%s/commits/%s/status?limit=%d&page=%d",
			gr.Owner, gr.Name, sha, giteaStatusPageSize, page)
		if err := teaAPI(repoPath, gr, http.MethodGet, path, &resp); err != nil {
			return nil, err
		}
		added := false
		for _, s := range resp.Statuses {
			if !seen[s.ID] {
				seen[s.ID] = true
				added = true
				all = append(all, s)
			}
		}
		if !added {
			break
		}
	}
	return all, nil
}

// giteaStatusState maps a Gitea commit status onto PipelineStatus. "warning" is
// not a pass, and anything unrecognised is reported as unfinished rather than
// green. Gitea reports both queued and running Actions jobs as "pending".
func giteaStatusState(status string) PipelineStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "success":
		return PipelineSuccess
	case "failure", "error", "warning":
		return PipelineFailed
	case "skipped":
		return PipelineSkipped
	default:
		return PipelinePending
	}
}

// combineGiteaStates folds job states into one: any failure wins, then any
// pending, then success. Skipped jobs only count when every job was skipped.
func combineGiteaStates(jobs []Job) PipelineStatus {
	combined := PipelineSkipped
	for _, j := range jobs {
		switch j.Status {
		case PipelineFailed:
			return PipelineFailed
		case PipelinePending:
			combined = PipelinePending
		case PipelineSuccess:
			if combined == PipelineSkipped {
				combined = PipelineSuccess
			}
		}
	}
	return combined
}

// giteaActionsRunRE extracts the run from an Actions job target URL.
var giteaActionsRunRE = regexp.MustCompile(`/actions/runs/(\d+)`)

// giteaPipelineFromStatuses builds the shared Pipeline shape: one job per
// status context. A commit's statuses can span several workflow runs, so ID and
// WebURL come from the first job that has the combined status (the failing run
// of a failed pipeline). ID is 0 for statuses that are not from Gitea Actions.
func giteaPipelineFromStatuses(gr *giteaRepo, branch, sha string, statuses []giteaCommitStatus) *Pipeline {
	base := strings.TrimRight(strings.TrimSpace(gr.Login.URL), "/")
	if base == "" {
		base = "https://" + gr.Host
	}

	p := &Pipeline{Ref: branch, SHA: sha}
	for _, s := range statuses {
		p.Jobs = append(p.Jobs, Job{
			ID:     s.ID,
			Name:   s.Context,
			Status: giteaStatusState(s.Status),
			WebURL: resolveGiteaURL(base, s.TargetURL),
		})
		if t, err := time.Parse(time.RFC3339, s.CreatedAt); err == nil {
			if p.CreatedAt.IsZero() || t.Before(p.CreatedAt) {
				p.CreatedAt = t
			}
		}
		if t, err := time.Parse(time.RFC3339, s.UpdatedAt); err == nil && t.After(p.UpdatedAt) {
			p.UpdatedAt = t
		}
	}
	p.Status = combineGiteaStates(p.Jobs)

	for _, j := range p.Jobs {
		if j.Status != p.Status {
			continue
		}
		p.WebURL = j.WebURL
		if m := giteaActionsRunRE.FindStringSubmatch(j.WebURL); m != nil {
			p.ID, _ = strconv.ParseInt(m[1], 10, 64)
		}
		break
	}
	if p.WebURL == "" {
		p.WebURL = fmt.Sprintf("%s/%s/%s/commit/%s", base, gr.Owner, gr.Name, sha)
	}
	return p
}

// resolveGiteaURL makes a target URL absolute; Gitea Actions sends paths
// relative to the instance.
func resolveGiteaURL(base, target string) string {
	if target == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return target
	}
	ref, err := url.Parse(target)
	if err != nil {
		return target
	}
	return b.ResolveReference(ref).String()
}

// giteaPipelineStatus reports the CI state of a branch head on a Gitea remote.
// A branch or repository the instance cannot show yields an explicit detail
// rather than an empty result that reads like "no pipelines".
func giteaPipelineStatus(repoPath, branch string) (*PipelineInfo, error) {
	info := &PipelineInfo{Branch: branch}
	fail := func(err error) (*PipelineInfo, error) {
		info.Detail = err.Error()
		return info, err
	}

	gr, err := resolveGiteaRepo(repoPath)
	if err != nil {
		return fail(err)
	}

	sha, err := giteaBranchHead(repoPath, branch, gr)
	if err != nil {
		return fail(err)
	}
	if sha == "" {
		info.Detail = fmt.Sprintf(
			"branch %s not found in %s/%s on %s (not pushed, deleted, or the repository is not visible to your tea login)",
			branch, gr.Owner, gr.Name, gr.Host)
		return info, nil
	}

	statuses, err := giteaCommitStatuses(repoPath, sha, gr)
	if err != nil {
		var notFound *errGiteaNotFound
		if errors.As(err, &notFound) {
			info.Detail = fmt.Sprintf(
				"commit %s not found in %s/%s on %s (or the repository is not visible to your tea login)",
				sha, gr.Owner, gr.Name, gr.Host)
			return info, nil
		}
		return fail(err)
	}
	if len(statuses) == 0 {
		return info, nil
	}

	info.Pipeline = giteaPipelineFromStatuses(gr, branch, sha, statuses)
	info.HasPipeline = true
	info.Status = info.Pipeline.Status
	return info, nil
}
