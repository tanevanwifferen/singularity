package flow

import (
	"slices"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// startRunFlow is a flow of a feature run with the beads x-a and x-b, with
// its round 1 reviewed with the verdict body.
func startRunFlow(t *testing.T, body string) (*Manager, *fakeQueue, Flow) {
	t.Helper()
	m, q := newDriven(t)
	req := startReq(t)
	req.RunID, req.BeadIDs, req.MaxRounds = "fr1", []string{"x-a", "x-b"}, 2
	f, err := m.Start(req)
	if err != nil {
		t.Fatal(err)
	}
	m.tick()
	finishSteps(t, m, q, f.ID)
	writeVerdict(t, m, f.ID, 1, 1, body)
	m.tick()
	got, err := m.Get(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m, q, got
}

func verdictOf(decision, beadList string) string {
	return `{"verdict": "` + decision + `", "summary": "s", "beads": ` + beadList + `}`
}

// TestBeadVerdictTable is the table of section 3.3 of the feature run plan,
// case by case, as the flow ends it.
func TestBeadVerdictTable(t *testing.T) {
	const (
		bothMet    = `[{"id":"x-a","result":"met"},{"id":"x-b","result":"met"}]`
		partial    = `[{"id":"x-a","result":"met"},{"id":"x-b","result":"not_attempted","detail":"no docs"}]`
		oneNotMet  = `[{"id":"x-a","result":"met"},{"id":"x-b","result":"not_met","detail":"no test"}]`
		notMetAndN = `[{"id":"x-a","result":"not_attempted"},{"id":"x-b","result":"not_met"}]`
		oneMissing = `[{"id":"x-a","result":"met"}]`
		nothing    = `[{"id":"x-a","result":"not_attempted"},{"id":"x-b","result":"not_attempted"}]`
	)
	cases := []struct {
		name     string
		body     string
		accepted bool
		// findings are substrings, one per finding, in order.
		findings []string
	}{
		{"accept, all met", verdictOf("accept", bothMet), true, nil},
		{"accept, one not_attempted, one met", verdictOf("accept", partial), true, nil},
		{"accept, one not_met", verdictOf("accept", oneNotMet), false, []string{"bead x-b is not met. no test"}},
		{"accept, not_met and not_attempted", verdictOf("accept", notMetAndN), false, []string{"bead x-b is not met"}},
		{"accept, a bead missing", verdictOf("accept", oneMissing), false,
			[]string{`bead x-b is missing from the verdict's "beads" list`}},
		{"accept, no beads field", `{"verdict":"accept"}`, false, []string{"x-a is missing", "x-b is missing"}},
		{"accept, empty list", verdictOf("accept", `[]`), false, []string{"x-a is missing", "x-b is missing"}},
		{"accept, beads of the wrong shape", verdictOf("accept", `{"x-a":"met"}`), false,
			[]string{"x-a is missing", "x-b is missing"}},
		{"accept, all not_attempted", verdictOf("accept", nothing), false,
			[]string{"nothing done: bead x-a", "nothing done: bead x-b"}},
		{"accept, unknown result", verdictOf("accept", `[{"id":"x-a","result":"met"},{"id":"x-b","result":"mostly"}]`),
			false, []string{`bead x-b is not met. unknown result "mostly"`}},
		{"accept, a bead twice with two results", verdictOf("accept", `[{"id":"x-a","result":"met"},`+
			`{"id":"x-b","result":"met"},{"id":"x-b","result":"not_attempted"}]`), false,
			[]string{"x-b is not met. the list has the bead twice"}},
		{"accept, case and space are forgiven; a stranger is ignored", verdictOf("accept",
			`[{"id":" x-a ","result":" Met "},{"id":"x-b","result":"MET"},{"id":"x-z","result":"not_met"}]`), true, nil},
		{"reject, all met", `{"verdict":"reject","findings":[{"severity":"blocker","detail":"own finding"}],"beads":` +
			bothMet + `}`, false, []string{"own finding"}},
		{"reject, no beads field", rejectVerdict("own finding"), false, []string{"own finding"}},
		{"accept with a blocker is a reject, as for every flow", `{"verdict":"accept","findings":[{"severity":"major",` +
			`"detail":"own finding"}],"beads":` + bothMet + `}`, false, []string{"own finding"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, q, f := startRunFlow(t, tc.body)
			round := f.Rounds[0]
			wantState, wantRound := StateRunning, RoundRejected
			if tc.accepted {
				wantState, wantRound = StateAccepted, RoundAccepted
			}
			if f.State != wantState || round.State != wantRound || round.Verdict == nil {
				t.Fatalf("flow %s, round %s %+v; want %s, %s", f.State, round.State, round.Verdict, wantState, wantRound)
			}
			// Only an accept fires the commit step.
			if (f.CommitTaskID != "") != tc.accepted {
				t.Errorf("commit task = %q, accepted %v", f.CommitTaskID, tc.accepted)
			}
			var details []string
			for _, finding := range round.Verdict.Findings {
				details = append(details, finding.Detail)
				if !finding.Severity.Blocking() {
					t.Errorf("finding %q has severity %s", finding.Detail, finding.Severity)
				}
			}
			if len(details) != len(tc.findings) {
				t.Fatalf("findings = %q, want %q", details, tc.findings)
			}
			for i, want := range tc.findings {
				if !strings.Contains(details[i], want) {
					t.Errorf("finding %d = %q, want %q", i, details[i], want)
				}
			}
			if tc.accepted {
				return
			}
			// The round continues as a reject: the fixer gets the findings.
			m.tick()
			batch := q.batches[len(q.batches)-1]
			if batch[0].Title != "f1 r2 fix" || !strings.Contains(batch[0].Prompt, tc.findings[0]) {
				t.Errorf("next batch = %q:\n%s", batch[0].Title, batch[0].Prompt)
			}
		})
	}
}

func TestBeadVerdictIsKeptOnTheRound(t *testing.T) {
	m, _, f := startRunFlow(t, verdictOf("accept",
		`[{"id":"x-b","result":"not_attempted","detail":"no docs"},{"id":"x-a","result":"met"}]`))
	want := []BeadResult{{ID: "x-a", Result: BeadMet}, {ID: "x-b", Result: BeadNotAttempted, Detail: "no docs"}}
	if got := f.Rounds[0].Verdict; !slices.Equal(got.Beads, want) || !slices.Equal(got.NotAttempted(), want[1:]) {
		t.Errorf("verdict beads = %+v", got.Beads)
	}
	// It survives a restart, and a copy does not share it.
	f.Rounds[0].Verdict.Beads[0].ID = "changed"
	restored := NewManager(newFakeQueue(), m.store)
	restored.Restore()
	again, err := restored.Get(f.ID)
	if err != nil || !slices.Equal(again.Rounds[0].Verdict.Beads, want) || again.RunID != "fr1" ||
		!slices.Equal(again.BeadIDs, []string{"x-a", "x-b"}) {
		t.Errorf("restored: %v %+v", err, again)
	}
}

// A run flow whose rounds all end in a read-as-reject ends rejected at the cap.
func TestBeadVerdictRejectedAtTheCap(t *testing.T) {
	m, q, f := startRunFlow(t, verdictOf("accept", `[]`))
	m.tick()
	finishSteps(t, m, q, f.ID)
	writeVerdict(t, m, f.ID, 2, 1, verdictOf("accept", `[]`))
	m.tick()
	if got, _ := m.Get(f.ID); got.State != StateRejected || got.CommitTaskID != "" {
		t.Errorf("flow = %s %q", got.State, got.CommitTaskID)
	}
}

// A flow outside a feature run reads no "beads" field, whatever it says, and
// asks for none.
func TestPlainFlowIgnoresBeadVerdicts(t *testing.T) {
	m, q := newDriven(t)
	f := startFlow(t, m, 0)
	m.tick()
	finishSteps(t, m, q, f.ID)
	writeVerdict(t, m, f.ID, 1, 1, verdictOf("accept", `[{"id":"x-a","result":"not_met"}]`))
	m.tick()
	got, _ := m.Get(f.ID)
	if got.State != StateAccepted || got.Rounds[0].Verdict.Beads != nil {
		t.Errorf("flow = %s %+v", got.State, got.Rounds[0].Verdict)
	}
	for _, spec := range q.batches[0] {
		for _, bad := range []string{"`beads`", `"beads"`, "feature run"} {
			if strings.Contains(spec.Prompt, bad) {
				t.Errorf("a plain flow's %s prompt says %q:\n%s", spec.Title, bad, spec.Prompt)
			}
		}
	}
}

func TestRunFlowPrompts(t *testing.T) {
	_, q, _ := startRunFlow(t, acceptVerdict)
	work, review := q.batches[0][0].Prompt, q.batches[0][1].Prompt
	for _, want := range []string{"This is a flow of a feature run", "ask_questions", "Do NOT run `git commit`"} {
		if !strings.Contains(work, want) {
			t.Errorf("work prompt lacks %q:\n%s", want, work)
		}
	}
	if strings.Contains(work, "do not stop and wait for an answer") {
		t.Errorf("the work prompt forbids the question its goal asks for:\n%s", work)
	}
	for _, want := range []string{`"beads": [`, `{"id": "x-a"`, `{"id": "x-b"`, "`beads` is required",
		`"not_attempted"`, "do not stop and wait for an answer"} {
		if !strings.Contains(review, want) {
			t.Errorf("review prompt lacks %q:\n%s", want, review)
		}
	}
	// The schema in the prompt is JSON that the parser takes.
	_, rest, _ := strings.Cut(review, "```json\n")
	schema, _, _ := strings.Cut(rest, "```")
	v, err := ParseVerdict([]byte(schema))
	if err != nil {
		t.Fatalf("schema: %v\n%s", err, schema)
	}
	judgeBeads(v, []byte(schema), []string{"x-a", "x-b"})
	if len(v.Beads) != 2 {
		t.Errorf("schema beads = %+v", v.Beads)
	}
}

func TestRunGoal(t *testing.T) {
	got := RunGoal(RunGoalSpec{
		RunID: "fr2", Branch: "feat/px-e1-export", Target: "px-e1", TargetTitle: "Export reports",
		Beads: []*beads.Issue{
			{ID: "px-e1.5", Title: "Permission check", IssueType: "task", Priority: 2, AcceptanceCriteria: "403 works",
				Dependencies: []beads.Dependency{{ID: "px-d1", DependencyType: "blocks", Status: "closed",
					IssueType: "decision", CloseReason: "semicolon,\nUTF-8 with BOM"}}},
			{ID: "px-e1.6", Title: "Docs", Dependencies: []beads.Dependency{{ID: "px-e1.4", DependencyType: "blocks",
				Status: "closed", IssueType: "task", CloseReason: "Closed"}}},
		},
		Done: []RunBead{{ID: "px-e1.1", Title: "Migration", Commits: map[string]string{"web": "0c9a5b2",
			"api": "1a2b3c4d5e6f7a8b9c0d"}}},
		Later: []RunBead{{ID: "px-e1.3", Title: "CSV writer"}},
		Rules: "Run make test.\n", Extra: "Be careful.", Dirty: []string{"api"},
		Leftovers: []RunLeftover{{FlowID: "f1", BeadIDs: []string{"px-e1.2"}, Why: "ended rejected after 3 round(s)"}},
	})
	order := []string{
		`Feature run fr2 — branch feat/px-e1-export — target px-e1 "Export reports".`,
		"This flow implements 2 beads. Do all of them; do nothing else of the feature.",
		"# Bead px-e1.5\n\nBead: px-e1.5\nTitle: Permission check",
		"## Acceptance criteria\n\n403 works",
		"- px-d1 (blocks, closed)\n  Decided: semicolon,\n  UTF-8 with BOM",
		"# Bead px-e1.6",
		"## Already on this branch (do not redo)\n\n- px-e1.1 Migration — api@1a2b3c4d5e6f, web@0c9a5b2",
		"## Not in this flow\n\nThe other beads of the feature are done elsewhere (in later flows, or by the run that holds them): px-e1.3 (CSV writer).\n" +
			"If your work needs them, stop and ask (ask_questions); do not implement them.",
		"## Uncommitted changes from earlier work",
		"- flow f1 (beads px-e1.2) ended rejected after 3 round(s)\n",
		"What belongs to any other bead is that bead's work",
		"ask (ask_questions) before you touch it.",
		"## House rules\n\nLater sections win on a conflict.\n\nRun make test.",
		"## Extra instructions\n\nBe careful.",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(got[at:], want)
		if i < 0 {
			t.Fatalf("goal lacks %q after byte %d:\n%s", want, at, got)
		}
		at += i + len(want)
	}
	if strings.Count(got, "Decided:") != 1 {
		t.Errorf("only a decision has a decision:\n%s", got)
	}
	small := RunGoal(RunGoalSpec{RunID: "fr1", Beads: []*beads.Issue{{ID: "x-a"}}})
	for _, absent := range []string{"## Already", "## Not in", "## Uncommitted", "## House", "## Extra"} {
		if strings.Contains(small, absent) {
			t.Errorf("an empty section %q:\n%s", absent, small)
		}
	}
	if !strings.Contains(small, "This flow implements 1 bead. Do it;") {
		t.Errorf("goal =\n%s", small)
	}
}
