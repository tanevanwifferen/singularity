package beads

import "testing"

func TestClaimable(t *testing.T) {
	held := func(status, assignee, run string) Issue {
		i := Issue{Status: status, Assignee: assignee, IssueType: "task"}
		if run != "" {
			i.Metadata = Metadata{MetaRun: run}
		}
		return i
	}
	for want, issue := range map[string]Issue{
		"":                   {Status: "open", IssueType: "task"},
		"closed":             {Status: "closed", IssueType: "task"},
		"decision":           {Status: "open", IssueType: "decision"},
		"type gate":          {Status: "open", IssueType: "gate"},
		"type message":       {Status: "open", IssueType: "message"},
		"type molecule":      {Status: "open", IssueType: "molecule"},
		"type merge-request": {Status: "open", IssueType: "merge-request"},
		"ephemeral record":   {Status: "open", IssueType: "task", Ephemeral: true},
		"template":           {Status: "open", IssueType: "epic", IsTemplate: true},
		"held by run fr3":    held("in_progress", "singularity", "fr3"),
		"held by bob":        held("in_progress", "bob", ""),
		"status in_progress": held("in_progress", "", ""),
		"status deferred":    held("deferred", "", ""),
		"status pinned":      held("pinned", "", ""),
	} {
		ok, why := Claimable(&issue)
		if why != want || ok != (want == "") {
			t.Errorf("Claimable(%+v) = %v %q, want %q", issue, ok, why, want)
		}
	}
	// Metadata of an ended claim holds nothing.
	released := held("open", "alice", "fr3")
	if ok, why := Claimable(&released); !ok {
		t.Errorf("a released bead: %q", why)
	}
}

func TestGraphWarnsAboutRecords(t *testing.T) {
	g, err := BuildGraph([]Issue{
		{ID: "x-1", Status: "open", IssueType: "message"},
	}, "x-1", GraphOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Warnings) != 1 || g.Warnings[0].Code != WarnNotWork {
		t.Errorf("warnings = %v", g.Warnings)
	}
}
