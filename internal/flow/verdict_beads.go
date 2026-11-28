package flow

// The verdict of a flow of a feature run judges each bead of the flow (plan
// section 3.3). This file has the rules for that "beads" list and the part of
// the prompts that asks for it. Like the rest of the verdict, every doubt is
// resolved against the work.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// judgeBeads reads the "beads" list of the verdict document data into v, for
// a flow with the beads ids, and reads an accept as a reject where the table
// of section 3.3 says so:
//
//   - every bead met: accept;
//   - some not_attempted, none not_met, at least one met: accept;
//   - any not_met, or a bead that is not in the list: reject, with a major
//     finding for each such bead;
//   - every bead not_attempted: reject, because nothing was done.
//
// A reject stays as it is. A list that is not a list of such objects counts
// as no list; a result that is none of the three words counts as not_met, as
// does a bead listed with two different results. Entries for beads that are
// not the flow's are dropped.
func judgeBeads(v *Verdict, data []byte, ids []string) {
	var raw struct {
		Beads []struct {
			ID     string `json:"id"`
			Result string `json:"result"`
			Detail string `json:"detail"`
		} `json:"beads"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		raw.Beads = nil
	}
	given := map[string]BeadResult{}
	for _, entry := range raw.Beads {
		id := strings.TrimSpace(entry.ID)
		if !slices.Contains(ids, id) {
			continue
		}
		r := BeadResult{ID: id, Detail: strings.TrimSpace(entry.Detail),
			Result: BeadResultKind(strings.ToLower(strings.TrimSpace(entry.Result)))}
		switch r.Result {
		case BeadMet, BeadNotMet, BeadNotAttempted:
		default:
			r.Result = BeadNotMet
			r.Detail = strings.TrimSpace(fmt.Sprintf("unknown result %q. %s", entry.Result, r.Detail))
		}
		if earlier, twice := given[id]; twice && earlier.Result != r.Result {
			r.Result, r.Detail = BeadNotMet, "the list has the bead twice, with different results"
		}
		given[id] = r
	}
	v.Beads = nil
	var short []Finding
	finding := func(format string, args ...any) {
		short = append(short, Finding{Severity: SeverityMajor, Detail: strings.TrimSpace(fmt.Sprintf(format, args...))})
	}
	met := 0
	for _, id := range ids {
		r, listed := given[id]
		if listed {
			v.Beads = append(v.Beads, r)
		}
		switch {
		case !listed:
			finding("bead %s is missing from the verdict's \"beads\" list, so it counts as not met", id)
		case r.Result == BeadNotMet:
			finding("bead %s is not met. %s", id, r.Detail)
		case r.Result == BeadMet:
			met++
		}
	}
	if v.Decision != DecisionAccept {
		return
	}
	why := "not every bead of the flow is met or not_attempted"
	if len(short) == 0 {
		if met > 0 {
			return
		}
		why = "nothing done: every bead of the flow is not_attempted"
		for _, r := range v.Beads {
			finding("nothing done: bead %s was not attempted. %s", r.ID, r.Detail)
		}
	}
	v.Decision = DecisionReject
	v.Findings = append(v.Findings, short...)
	v.Summary = strings.TrimSuffix(fmt.Sprintf("the accept is read as a reject, because %s (the reviewer said: %s)",
		why, v.Summary), " (the reviewer said: )")
}

// NotAttempted are the beads that the verdict says were not attempted.
func (v *Verdict) NotAttempted() []BeadResult {
	var out []BeadResult
	for _, r := range v.Beads {
		if r.Result == BeadNotAttempted {
			out = append(out, r)
		}
	}
	return out
}

// writeBeadsSchema adds the "beads" field to the verdict schema of the review
// prompt of a flow that has beads.
func writeBeadsSchema(b *strings.Builder, ids []string) {
	if len(ids) == 0 {
		return
	}
	b.WriteString(",\n  \"beads\": [")
	for i, id := range ids {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(b, "\n    {\"id\": %q, \"result\": %q, \"detail\": \"...\"}", id, BeadNotMet)
	}
	b.WriteString("\n  ]")
}

// writeBeadsRules says what the "beads" field must hold and how it is read.
func writeBeadsRules(b *strings.Builder, ids []string) {
	if len(ids) == 0 {
		return
	}
	fmt.Fprintf(b, "- `beads` is required: one entry for each bead of this flow (%s). Judge each bead\n",
		strings.Join(ids, ", "))
	b.WriteString("  against its own description and acceptance criteria.\n")
	fmt.Fprintf(b, "- `result` must be exactly %q (the work meets the bead), %q (the work attempts the\n",
		BeadMet, BeadNotMet)
	fmt.Fprintf(b, "  bead and falls short) or %q (the tree has no work for the bead). Say why in\n",
		BeadNotAttempted)
	fmt.Fprintf(b, "  `detail` for anything but %q.\n", BeadMet)
	fmt.Fprintf(b, "- An %q is read as a reject when a bead is %q or is missing from the list, and\n",
		DecisionAccept, BeadNotMet)
	fmt.Fprintf(b, "  when every bead is %q.\n", BeadNotAttempted)
	fmt.Fprintf(b, "- You may %s when the work that is there is correct, at least one bead is %q and the\n",
		DecisionAccept, BeadMet)
	fmt.Fprintf(b, "  others are %q: those go into a later flow. A bead that is only %q needs no\n",
		BeadNotAttempted, BeadNotAttempted)
	b.WriteString("  finding. Never call half-done work for a bead not_attempted.\n")
}

// writeWorkInput is writeNoUserInput for a work step. An agent of a feature
// run flow may ask one kind of question, which `feature wait` reports.
func writeWorkInput(b *strings.Builder, f *Flow) {
	if f.RunID == "" {
		writeNoUserInput(b)
		return
	}
	b.WriteString("You are running unattended. If a detail is ambiguous or underspecified, use your\n")
	b.WriteString("best judgment, make a reasonable assumption, and say what you assumed in your\n")
	b.WriteString("report. This is a flow of a feature run, so there is an exception: when your\n")
	b.WriteString("work needs a bead that is not in this flow, or a decision that no bead and no\n")
	b.WriteString("house rule gives, or when you would remove or rewrite uncommitted work of a\n")
	b.WriteString("bead that is not in this flow, ask with the ask_questions tool and wait for the\n")
	b.WriteString("answer. Do not guess a decision.\n\n")
}
