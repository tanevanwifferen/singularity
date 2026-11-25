package git

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// teaNotFoundBody is what `tea api` prints, with exit status 0, for a 404.
const teaNotFoundBody = `{"message":"not found","url":"https://gitea.example.com/api/swagger"}`

// stubTrackingRef pins what refs/remotes/origin/<branch> resolves to.
func stubTrackingRef(t *testing.T, sha string) {
	t.Helper()
	prev := originTrackingSHA
	originTrackingSHA = func(string, string) string { return sha }
	t.Cleanup(func() { originTrackingSHA = prev })
}

// stubGiteaAPI answers `tea api` by request path; unknown paths get a 404 body.
func stubGiteaAPI(t *testing.T, responses map[string]string) *[]recordedCall {
	t.Helper()
	installedCLIs(t, teaBin)
	stubRemote(t, "https://gitea.example.com/acme/widget.git", nil)
	stubTrackingRef(t, "")
	return fakeCLI(t, func(c recordedCall) cliResult {
		if c.Args[0] == "logins" {
			return cliResult{Stdout: teaLoginsJSON(teaLogin{
				Name: "example", URL: "https://gitea.example.com", User: "dev",
			})}
		}
		if body, ok := responses[c.Args[len(c.Args)-1]]; ok {
			return cliResult{Stdout: body}
		}
		return cliResult{Stdout: teaNotFoundBody}
	})
}

const (
	branchPath = "/repos/acme/widget/branches/fix%2Fthing"
	headBody   = `{"name":"fix/thing","commit":{"id":"abc123"}}`
)

func statusPath(page int) string {
	return fmt.Sprintf("/repos/acme/widget/commits/abc123/status?limit=50&page=%d", page)
}

// statusPage renders a combined-status page, one entry per state, numbered from
// firstID. Entry N belongs to Actions run 100+N.
func statusPage(firstID int, states ...string) string {
	entries := make([]string, len(states))
	for i, state := range states {
		id := firstID + i
		entries[i] = fmt.Sprintf(`{"id":%d,"status":%q,"state":null,"context":"CI / job%d (pull_request)",
			"target_url":"/acme/widget/actions/runs/%d/jobs/%d",
			"created_at":"2026-11-25T12:5%d:00Z","updated_at":"2026-11-25T12:5%d:30Z"}`,
			id, state, id, 100+id, id, id%10, id%10)
	}
	return fmt.Sprintf(`{"state":"ignored","sha":"abc123","total_count":%d,"statuses":[%s]}`,
		len(states), strings.Join(entries, ","))
}

func TestGiteaPipelineStatusCombinesCommitStatuses(t *testing.T) {
	tests := []struct {
		name   string
		states []string
		want   PipelineStatus
		runID  int64
	}{
		{"success with skipped", []string{"skipped", "success", "skipped", "success"}, PipelineSuccess, 102},
		{"failure", []string{"success", "skipped", "failure"}, PipelineFailed, 103},
		{"error", []string{"success", "error"}, PipelineFailed, 102},
		{"warning", []string{"success", "warning"}, PipelineFailed, 102},
		{"failure beats pending", []string{"pending", "failure"}, PipelineFailed, 102},
		{"pending with skipped and success", []string{"success", "skipped", "pending"}, PipelinePending, 103},
		{"unknown state is not green", []string{"success", "mystery"}, PipelinePending, 102},
		{"all skipped", []string{"skipped", "skipped"}, PipelineSkipped, 101},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := statusPage(1, tt.states...)
			stubGiteaAPI(t, map[string]string{
				branchPath: headBody,
				// A repeated page (instance ignoring ?page=) must end the loop.
				statusPath(1): page,
				statusPath(2): page,
			})

			info, err := giteaPipelineStatus("/repo", "fix/thing")
			if err != nil {
				t.Fatalf("giteaPipelineStatus failed: %v", err)
			}
			if !info.HasPipeline || info.Pipeline == nil {
				t.Fatalf("info = %+v, want a pipeline", info)
			}
			if info.Status != tt.want || info.Pipeline.Status != tt.want {
				t.Errorf("status = %q / %q, want %q", info.Status, info.Pipeline.Status, tt.want)
			}
			p := info.Pipeline
			if p.ID != tt.runID || p.Ref != "fix/thing" || p.SHA != "abc123" {
				t.Errorf("pipeline = id %d ref %q sha %q, want id %d", p.ID, p.Ref, p.SHA, tt.runID)
			}
			if len(p.Jobs) != len(tt.states) {
				t.Errorf("jobs = %d, want %d", len(p.Jobs), len(tt.states))
			}
			wantURL := fmt.Sprintf("https://gitea.example.com/acme/widget/actions/runs/%d/jobs/%d", tt.runID, tt.runID-100)
			if p.WebURL != wantURL {
				t.Errorf("web url = %q, want %q", p.WebURL, wantURL)
			}
			if p.CreatedAt.IsZero() || !p.UpdatedAt.After(p.CreatedAt) {
				t.Errorf("times = %v / %v", p.CreatedAt, p.UpdatedAt)
			}
		})
	}
}

func TestGiteaPipelineStatusReadsEveryPage(t *testing.T) {
	// The instance caps pages below the requested size, and the failure is on
	// the second one.
	stubGiteaAPI(t, map[string]string{
		branchPath:    headBody,
		statusPath(1): statusPage(1, "success", "success"),
		statusPath(2): statusPage(3, "failure"),
		statusPath(3): `{"state":"pending","total_count":0,"statuses":null}`,
	})

	info, err := giteaPipelineStatus("/repo", "fix/thing")
	if err != nil {
		t.Fatalf("giteaPipelineStatus failed: %v", err)
	}
	if info.Status != PipelineFailed || len(info.Pipeline.Jobs) != 3 {
		t.Errorf("info = %+v, want failed with 3 jobs", info)
	}
}

func TestGiteaPipelineStatusNoStatuses(t *testing.T) {
	// Gitea says "pending" for a commit without any status.
	stubGiteaAPI(t, map[string]string{
		branchPath:    headBody,
		statusPath(1): `{"state":"pending","sha":"abc123","total_count":0,"statuses":null}`,
	})

	info, err := giteaPipelineStatus("/repo", "fix/thing")
	if err != nil {
		t.Fatalf("giteaPipelineStatus failed: %v", err)
	}
	if info.HasPipeline || info.Pipeline != nil || info.Status != "" || info.Detail != "" {
		t.Errorf("info = %+v, want no pipeline", info)
	}
}

func TestGiteaPipelineStatusDeletedBranchUsesTrackingRef(t *testing.T) {
	page := statusPage(1, "success")
	stubGiteaAPI(t, map[string]string{statusPath(1): page, statusPath(2): page})
	stubTrackingRef(t, "abc123")

	info, err := giteaPipelineStatus("/repo", "fix/thing")
	if err != nil {
		t.Fatalf("giteaPipelineStatus failed: %v", err)
	}
	if !info.HasPipeline || info.Status != PipelineSuccess {
		t.Errorf("info = %+v, want success for the tracking ref's commit", info)
	}
}

func TestGiteaPipelineStatusUnknownBranchOrCommit(t *testing.T) {
	for name, tracking := range map[string]string{"branch": "", "commit": "abc123"} {
		t.Run(name, func(t *testing.T) {
			stubGiteaAPI(t, nil)
			stubTrackingRef(t, tracking)

			info, err := giteaPipelineStatus("/repo", "fix/thing")
			if err != nil {
				t.Fatalf("a 404 is not an error: %v", err)
			}
			if info.HasPipeline || !strings.Contains(info.Detail, name) || !strings.Contains(info.Detail, "not found") {
				t.Errorf("info = %+v, want no pipeline and a %q not-found detail", info, name)
			}
		})
	}
}

func TestGiteaPipelineStatusSurfacesAPIErrors(t *testing.T) {
	t.Run("error body with exit status 0", func(t *testing.T) {
		stubGiteaAPI(t, map[string]string{branchPath: `{"message":"token is required","url":"x"}`})

		info, err := giteaPipelineStatus("/repo", "fix/thing")
		if err == nil || info.HasPipeline || !strings.Contains(info.Detail, "token is required") {
			t.Errorf("info = %+v err = %v, want the API message", info, err)
		}
	})

	t.Run("tea fails", func(t *testing.T) {
		installedCLIs(t, teaBin)
		stubRemote(t, "https://gitea.example.com/acme/widget.git", nil)
		fakeCLI(t, func(c recordedCall) cliResult {
			if c.Args[0] == "logins" {
				return cliResult{Stdout: teaLoginsJSON(teaLogin{Name: "example", URL: "https://gitea.example.com"})}
			}
			return cliResult{Stderr: "dial tcp: timeout", Err: errors.New("exit status 1")}
		})

		info, err := giteaPipelineStatus("/repo", "fix/thing")
		if err == nil || !strings.Contains(info.Detail, "dial tcp") {
			t.Errorf("info = %+v err = %v, want the tea error", info, err)
		}
	})
}
