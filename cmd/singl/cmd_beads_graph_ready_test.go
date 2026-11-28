package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A ready bead of the graph carries a hold warning exactly when the really
// installed `bd ready` does not offer it. This pins the rules of
// internal/beads/graph_holds.go to bd itself.
func TestBeadsGraphHoldWarningsAgreeWithBdReady(t *testing.T) {
	if testing.Short() {
		t.Skip("builds some seventy beads with a real bd")
	}
	h, run := realBd(t)
	run("init", "--non-interactive", "--prefix=rd", "--skip-agents", "--skip-hooks")
	create := func(id string, extra ...string) {
		run(append([]string{"create", "--id=rd-" + id, "--title=Title " + id, "--type=task"}, extra...)...)
	}
	// family creates the beads; "a.1" is created as a child of "a".
	family := func(ids ...string) {
		for _, id := range ids {
			if i := strings.LastIndex(id, "."); i > 0 {
				create(id, "--deps=parent-child:rd-"+id[:i])
			} else {
				create(id)
			}
		}
	}
	dep := func(from, to, kind string) { run("dep", "add", "rd-"+from, "rd-"+to, "--type="+kind) }
	shut := func(id string) { run("close", "rd-"+id, "--force") }

	// A parent that waits for a bead with an open child.
	family("s", "s.1", "q", "q.1", "q.1.1")
	dep("q", "s", "waits-for")
	// The bead waited for is closed, its child is not.
	family("cs", "cs.1", "cw", "cw.1")
	dep("cw", "cs", "waits-for")
	shut("cs")
	// Gates that are open: no children, and all children closed.
	family("n", "nw", "nw.1", "d", "d.1", "dw", "dw.1")
	dep("nw", "n", "waits-for")
	dep("dw", "d", "waits-for")
	shut("d.1")
	// The any-children gate, before and after the first child closes.
	family("a", "a.1", "a.2", "b", "b.1", "b.2")
	create("aw", "--waits-for=rd-a", "--waits-for-gate=any-children")
	create("bw", "--waits-for=rd-b", "--waits-for-gate=any-children")
	shut("b.1")
	// A graph calls their waiters ready only once a and b are closed.
	shut("a")
	shut("b")
	// Blocks on a parent, at two heights, and past a closed parent.
	family("bl", "g", "g.1", "g.1.1", "cg", "cg.1", "cg.1.1", "k", "k.1")
	dep("g", "bl", "blocks")
	dep("cg", "bl", "blocks")
	dep("k", "bl", "conditional-blocks")
	shut("cg.1")
	// A claim with no assignee, and statuses on a bead and on its parent.
	family("ip", "df", "df.1", "u", "u.1", "u.1.1", "cu", "cu.1")
	run("update", "rd-ip", "--status=in_progress")
	run("update", "rd-df", "--status=deferred")
	// defer_until with the status set back to open: on the bead, on its
	// parent, on its grandparent, and on a closed parent.
	family("du", "pu", "pu.1")
	for _, id := range []string{"rd-du", "rd-pu", "rd-u"} {
		run("update", id, "--defer=+30d")
		run("update", id, "--status=open")
	}
	run("update", "rd-cu", "--defer=+30d")
	shut("cu")

	var offered []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(run("ready", "--limit=0", "--json")), &offered); err != nil {
		t.Fatal(err)
	}
	inBdReady := map[string]bool{}
	for _, issue := range offered {
		inBdReady[issue.ID] = true
	}
	holdCodes := []string{"status_not_open", "waits_for_gate", "parent_blocked", "deferred_until", "gate_open"}

	// A bead with open children is waiting in a graph, so the targets are
	// leaves and the beads whose gate the graph does not read.
	targets := []string{"q.1.1", "cw.1", "nw.1", "dw.1", "aw", "bw", "g.1.1", "cg.1.1", "k.1",
		"ip", "df.1", "du", "pu.1", "u.1.1", "cu.1"}
	seen := map[string]int{}
	for _, id := range targets {
		m := h.jsonOf("graph", "--project", "x", "--id", "rd-"+id)
		held := map[string][]string{}
		for _, entry := range m["warnings"].([]any) {
			w := entry.(map[string]any)
			if code := w["code"].(string); slices.Contains(holdCodes, code) {
				held[w["bead"].(string)] = append(held[w["bead"].(string)], code)
			}
		}
		for _, entry := range m["beads"].([]any) {
			bead := entry.(map[string]any)
			name := bead["id"].(string)
			if bead["state"] != "ready" {
				continue
			}
			seen[name] = len(held[name])
			if inBdReady[name] != (len(held[name]) == 0) {
				t.Errorf("graph of rd-%s: %s has hold warnings %v, but bd ready offers it: %v",
					id, name, held[name], inBdReady[name])
			}
		}
	}
	for _, id := range targets {
		if _, ok := seen["rd-"+id]; !ok {
			t.Errorf("rd-%s was not compared: its graph does not call it ready", id)
		}
	}
	// The comparison is only worth something if both kinds took part.
	free, warned := 0, 0
	for _, n := range seen {
		if n == 0 {
			free++
		} else {
			warned++
		}
	}
	if free < 5 || warned < 8 {
		t.Errorf("compared %d free and %d held beads: %v", free, warned, seen)
	}
}
