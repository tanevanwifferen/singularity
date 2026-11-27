package main

// `beads graph`: a target bead and every bead it needs, as a readable tree.
// The daemon computes the graph; this file only draws it.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitlab.com/tanevanwifferen1/singularity/internal/api"
	"gitlab.com/tanevanwifferen1/singularity/internal/beads"
)

// beadsGraphEnvelope is the --json answer.
type beadsGraphEnvelope struct {
	*api.BeadsGraph
	ResolvedFrom string `json:"resolved_from"`
}

func runBeadsGraph(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("beads-graph", flag.ContinueOnError)
	target := addBeadsTargetFlags(fs)
	id := fs.String("id", "", "target issue ID (required)")
	var opts api.BeadsGraphOptions
	fs.BoolVar(&opts.AllStates, "all-states", false, "show closed beads too")
	fs.IntVar(&opts.Depth, "depth", 0, "show only beads at most this many edges from the target (0: all)")
	if code, done := parseArgs(fs, args); done {
		return code
	}
	switch {
	case *id == "":
		fmt.Fprintln(os.Stderr, "error: --id is required")
		return 2
	case opts.Depth < 0:
		fmt.Fprintln(os.Stderr, "error: --depth must be 0 or more")
		return 2
	}
	c, choice, code := beadsSession(ctx, target)
	if c == nil {
		return code
	}
	tctx, cancel := withTimeout(ctx)
	defer cancel()
	graph, err := c.BeadsGraph(tctx, api.BeadsGraphRequest{BeadsTarget: choice.target, ID: *id, Options: opts})
	if err != nil {
		return die(err)
	}
	if globals.json {
		return printJSON(beadsGraphEnvelope{BeadsGraph: graph, ResolvedFrom: choice.from})
	}
	// Printed as it is: the tree's columns would not survive a markdown
	// renderer.
	fmt.Print(fmtBeadsGraph(graph, opts))
	return 0
}

// maxTitleColumn bounds how far the suffixes are pushed to the right; a
// longer title just pushes its own.
const maxTitleColumn = 48

// fmtBeadsGraph draws a graph: a header, then one row per bead by layer.
func fmtBeadsGraph(g *api.BeadsGraph, opts api.BeadsGraphOptions) string {
	byID := map[string]api.BeadsGraphBead{}
	idWidth, titleWidth := 0, 0
	for _, b := range g.Beads {
		byID[b.ID] = b
		idWidth = max(idWidth, utf8.RuneCountInString(b.ID))
		titleWidth = min(max(titleWidth, utf8.RuneCountInString(oneLine(b.Title))), maxTitleColumn)
	}

	who := g.Project
	if who == "" {
		who = g.Repo
	}
	subject := g.Target
	target, targetShown := byID[g.Target]
	if targetShown {
		subject = fmt.Sprintf("%s %s (%s)", g.Target, oneLine(target.Title), target.Type)
	}
	run := "none"
	if g.Run != nil {
		run = *g.Run
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s · %s · %d %s · run: %s\n", who, subject, g.Counts.Total, plural(g.Counts.Total, "bead"), run)

	if len(g.Overlaps) > 0 {
		parts := make([]string, len(g.Overlaps))
		for i, o := range g.Overlaps {
			var detail []string
			for _, s := range []string{o.Branch, o.State} {
				if s != "" {
					detail = append(detail, oneLine(s))
				}
			}
			parts[i] = fmt.Sprintf("%s is held by run %s", o.Bead, oneLine(o.Run))
			if len(detail) > 0 {
				parts[i] += " (" + strings.Join(detail, ", ") + ")"
			}
		}
		fmt.Fprintf(&out, "Overlaps: %s\n", strings.Join(parts, "; "))
	}
	var decisions, warnings []string
	for _, w := range g.Warnings {
		if w.Code == beads.WarnDecisionOpen {
			decisions = append(decisions, w.Bead)
		} else {
			warnings = append(warnings, oneLine(w.Detail))
		}
	}
	if len(decisions) > 0 {
		fmt.Fprintf(&out, "Decisions open: %s\n", strings.Join(decisions, ", "))
	}
	for _, w := range warnings {
		fmt.Fprintf(&out, "Warning: %s\n", w)
	}
	out.WriteString("\n")

	for layer, ids := range g.Layers {
		label := fmt.Sprintf("L%d", layer)
		for _, id := range ids {
			b := byID[id]
			row := fmt.Sprintf("%-3s %s %-*s  P%d %-9s %-*s  %s", label, graphSymbol(b), idWidth, b.ID,
				b.Priority, b.Type, titleWidth, oneLine(b.Title), graphSuffix(g, byID, b, target.Type))
			out.WriteString(strings.TrimRight(row, " ") + "\n")
			label = ""
		}
	}
	if !opts.AllStates && g.Counts.Closed > 0 {
		if len(g.Beads) > 0 {
			out.WriteString("\n")
		}
		fmt.Fprintf(&out, "%d closed %s not shown (--all-states shows them)\n",
			g.Counts.Closed, plural(g.Counts.Closed, "bead"))
	}
	return out.String()
}

func graphSymbol(b api.BeadsGraphBead) string {
	switch {
	case b.State == beads.GraphClosed:
		return "✓"
	case b.Type == "decision":
		return "◆"
	}
	return "○"
}

// graphSuffix is what follows a title: labels, then what is special about
// the bead, then the unfinished beads it needs.
func graphSuffix(g *api.BeadsGraph, byID map[string]api.BeadsGraphBead, b api.BeadsGraphBead, targetType string) string {
	var parts []string
	if len(b.Labels) > 0 {
		parts = append(parts, "["+oneLine(strings.Join(b.Labels, ", "))+"]")
	}
	switch {
	case b.State == beads.GraphNeedsDecision, b.State == beads.GraphClosed:
		parts = append(parts, b.State)
	case b.State == beads.GraphHeld && b.HeldBy != nil:
		parts = append(parts, "held by "+oneLine(b.HeldBy.Actor))
	case b.State == beads.GraphBlockedByRun && b.HeldBy != nil && b.HeldBy.Bead == "":
		parts = append(parts, "held by run "+oneLine(b.HeldBy.Run))
	case b.Via == beads.ViaDependency && targetType == "epic":
		parts = append(parts, "(outside the epic)")
	}
	if b.State == beads.GraphClosed {
		return strings.Join(parts, " ")
	}

	childEdge := map[string]bool{}
	for _, e := range g.Edges {
		if e.From == b.ID && e.Type == "parent-child" {
			childEdge[e.Needs] = true
		}
	}
	var needs []string
	for _, id := range b.Needs {
		needed := byID[id]
		if needed.State == beads.GraphClosed {
			continue
		}
		// A needed bead that somebody else holds is always named. The
		// other children of the bead are one word.
		name := id
		switch h := needed.HeldBy; {
		case h != nil && h.Bead == "":
			name += " [" + oneLine(h.Run+h.Actor) + "]"
		case childEdge[id]:
			name = "children"
		}
		if !slices.Contains(needs, name) {
			needs = append(needs, name)
		}
	}
	if len(needs) > 0 {
		parts = append(parts, "← "+strings.Join(needs, ", "))
	}
	return strings.Join(parts, " ")
}

// oneLine keeps bd's free text from breaking a row or driving the terminal.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
