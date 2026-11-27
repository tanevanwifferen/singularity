package beads_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
)

// layout builds <tmp>/proj/{api,web} as git repositories.
func layout(t *testing.T) (root, api, web string) {
	t.Helper()
	root = filepath.Join(tempDir(t), "proj")
	api, web = filepath.Join(root, "api"), filepath.Join(root, "web")
	beadstest.GitRepo(t, api)
	beadstest.GitRepo(t, web)
	return root, api, web
}

func projectRef(handle string, repos ...string) beads.ProjectRef {
	p := beads.ProjectRef{Handle: handle, Name: handle}
	for _, r := range repos {
		p.Repos = append(p.Repos, beads.RepoRef{Name: filepath.Base(r), Path: r})
	}
	return p
}

func dirs(ws []beads.Workspace) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Repo+"="+w.BeadsDir)
	}
	return out
}

func TestResolveRule(t *testing.T) {
	root, api, web := layout(t)
	p := projectRef("proj-x", api, web)

	if got := beads.Resolve(&p, "", beads.MainRepoOf); got != nil {
		t.Errorf("none: %v", dirs(got))
	}

	apiBeads := beadstest.Workspace(t, api, "api")
	webBeads := beadstest.Workspace(t, web, "web")
	want := []string{"api=" + apiBeads, "web=" + webBeads}
	if got := dirs(beads.Resolve(&p, "", beads.MainRepoOf)); !reflect.DeepEqual(got, want) {
		t.Errorf("per repo = %v, want %v", got, want)
	}
	// Naming a repo makes its workspace the primary one.
	want = []string{"web=" + webBeads, "api=" + apiBeads}
	if got := dirs(beads.Resolve(&p, web, beads.MainRepoOf)); !reflect.DeepEqual(got, want) {
		t.Errorf("per repo, web first = %v, want %v", got, want)
	}

	// The project root's .beads wins over every per-repo one.
	rootBeads := beadstest.Workspace(t, root, "root")
	if got := dirs(beads.Resolve(&p, web, beads.MainRepoOf)); !reflect.DeepEqual(got, []string{"=" + rootBeads}) {
		t.Errorf("root = %v", got)
	}
}

func TestResolveWorktreeUsesMainRepo(t *testing.T) {
	_, api, web := layout(t)
	apiBeads := beadstest.Workspace(t, api, "api")
	wt := filepath.Join(tempDir(t), "feat", "api")
	beadstest.Git(t, api, "worktree", "add", "-q", "-b", "feat", wt)
	// The worktree has a .beads of its own, as a committed config.yaml
	// gives every worktree one. It must never be used.
	beadstest.Workspace(t, wt, "wrong")

	want := []string{"=" + apiBeads}
	if got := dirs(beads.Resolve(nil, wt, beads.MainRepoOf)); !reflect.DeepEqual(got, want) {
		t.Errorf("bare worktree = %v, want %v", got, want)
	}
	// A project that lists the worktree as a repo still maps it.
	p := projectRef("proj-wt", wt, web)
	p.Repos[0].Name = "api"
	if got := dirs(beads.Resolve(&p, "", beads.MainRepoOf)); !reflect.DeepEqual(got, []string{"api=" + apiBeads}) {
		t.Errorf("project with worktree repo = %v", got)
	}
	// A subdirectory of a bare repo resolves to its main checkout.
	sub := filepath.Join(api, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := dirs(beads.Resolve(nil, sub, beads.MainRepoOf)); !reflect.DeepEqual(got, want) {
		t.Errorf("subdirectory = %v", got)
	}
}

func TestProjectRoot(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	cases := []struct {
		name string
		p    beads.ProjectRef
		want string
	}{
		{"configured root", beads.ProjectRef{Root: "/code/x/", Repos: []beads.RepoRef{{Path: "/other/a"}}}, "/code/x"},
		{"single repo is its own root", projectRef("p", "/code/a"), "/code/a"},
		{"common parent", projectRef("p", "/code/x/a", "/code/x/sub/b"), "/code/x"},
		{"never the filesystem root", projectRef("p", "/code/a", "/srv/b"), ""},
		// bd keeps global state in ~/.beads.
		{"never home", projectRef("p", filepath.Join(home, "a"), filepath.Join(home, "b")), ""},
		{"no repos", beads.ProjectRef{}, ""},
	}
	for _, c := range cases {
		if got := beads.ProjectRoot(c.p); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestProjectsForPath(t *testing.T) {
	root, api, web := layout(t)
	other := filepath.Join(tempDir(t), "other")
	beadstest.GitRepo(t, other)
	projects := []beads.ProjectRef{
		projectRef("proj-all", api, web, other),
		projectRef("proj-x", api, web),
		projectRef("proj-other", other),
	}
	handles := func(path string) []string {
		var out []string
		for _, p := range beads.ProjectsForPath(projects, path, beads.MainRepoOf) {
			out = append(out, p.Handle)
		}
		return out
	}

	// A repo in two projects: the more specific project comes first.
	if got := handles(api); !reflect.DeepEqual(got, []string{"proj-x", "proj-all"}) {
		t.Errorf("repo = %v", got)
	}
	// A worktree is its main repository.
	base := tempDir(t)
	wt := filepath.Join(base, "feat", "api")
	beadstest.Git(t, api, "worktree", "add", "-q", "-b", "feat", wt)
	if got := handles(wt); len(got) == 0 || got[0] != "proj-x" {
		t.Errorf("worktree = %v", got)
	}
	// A workflow directory is not a repository; its children are.
	if got := handles(filepath.Join(base, "feat")); len(got) == 0 || got[0] != "proj-x" {
		t.Errorf("workflow dir = %v", got)
	}
	// The plain parent of the repos is not owned until it is the
	// configured root or holds a .beads.
	beadstest.Workspace(t, root, "x")
	if got := handles(root); len(got) == 0 || got[0] != "proj-x" {
		t.Errorf("project root = %v", got)
	}
	if got := handles(tempDir(t)); got != nil {
		t.Errorf("unrelated path = %v", got)
	}
}
