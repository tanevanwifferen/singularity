package views

import (
	"fmt"
	"strings"
	"unicode"

	"gitlab.com/tanevanwifferen1/singularity/internal/service"
	"gitlab.com/tanevanwifferen1/singularity/internal/theme"
)

// beadsChromeLines are the header, flash, separator and help lines.
const beadsChromeLines = 7

// cleanText drops control characters from issue text, which anyone filing
// an issue controls, so it cannot drive the terminal.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

func beadLine(s string) string { return strings.ReplaceAll(cleanText(s), "\n", " ") }

func clipRunes(s string, width int) string {
	r := []rune(s)
	if width <= 1 || len(r) <= width {
		return s
	}
	return string(r[:width-1]) + "…"
}

// header names the project and the beads prefix.
func (v *BeadsView) header() string {
	th := theme.GetTheme()
	name := v.name
	if v.res != nil && v.res.ProjectName != "" {
		name = v.res.ProjectName
	}
	parts := []string{th.DashboardTitle.Render(" Beads — " + name + " ")}
	if v.phase == beadsReady && v.res != nil {
		switch workspaces := v.res.Workspaces; {
		case len(workspaces) == 1:
			parts = append(parts, th.MutedTextStyle.Render("prefix "+workspaces[0].Prefix))
		case len(workspaces) > 1:
			each := make([]string, len(workspaces))
			for i, w := range workspaces {
				each[i] = fmt.Sprintf("%s[%s]", w.Repo, w.Prefix)
			}
			parts = append(parts, th.MutedTextStyle.Render(strings.Join(each, " ")))
		}
		parts = append(parts, th.MutedTextStyle.Render(fmt.Sprintf("filter: %s (%d)", v.filter, len(v.issues))))
	}
	if v.loading {
		parts = append(parts, th.MutedTextStyle.Render("loading…"))
	}
	return strings.Join(parts, "  ")
}

// View renders the beads view.
func (v *BeadsView) View() string {
	th := theme.GetTheme()
	var s strings.Builder
	s.WriteString(v.header() + "\n")

	if v.confirm.Visible {
		s.WriteString("\n" + v.confirm.Render(modalWidth(v.width)))
		return s.String()
	}
	if v.picker.visible {
		s.WriteString("\n" + v.renderPicker())
		return s.String()
	}
	if v.flash != "" {
		for _, line := range wordWrap(beadLine(v.flash), max(v.width-2, 20)) {
			s.WriteString(th.DashboardAccentStyle.Render(" "+line) + "\n")
		}
	}
	if v.busy != "" {
		s.WriteString(th.MutedTextStyle.Render(" "+v.busy) + "\n")
	}

	switch {
	case v.output != "":
		s.WriteString(v.renderOutput())
	case v.loading && v.res == nil:
		s.WriteString("\n" + th.MutedTextStyle.Render(" ⠿ Loading beads for "+v.name+"…") + "\n")
	case v.phase == beadsNotInstalled:
		s.WriteString(v.renderExplanation(
			"beads is not installed: the daemon found no `bd` command.",
			"beads is an issue tracker for coding agents.",
			"[i] Install beads"))
	case v.phase == beadsNotInitialized:
		s.WriteString(v.renderExplanation(
			v.name+" has no beads database (.beads) yet.",
			"Initialising runs `bd init` in the main repository.",
			"[i] Initialise beads in this repo"))
	case v.phase == beadsFailed:
		s.WriteString("\n")
		message := "unknown error"
		if v.err != nil {
			message = v.err.Error()
		}
		for _, line := range wordWrap(beadLine(message), max(v.width-2, 20)) {
			s.WriteString(th.DashboardErrorStyle.Render(" "+line) + "\n")
		}
		s.WriteString("\n" + th.MutedTextStyle.Render(" r to retry") + "\n")
	case v.showDetail:
		s.WriteString(v.renderDetail())
	case v.runs.open:
		s.WriteString(v.renderRunDetail())
	default:
		s.WriteString(v.renderRunsSection())
		s.WriteString(v.renderList())
	}

	s.WriteString(renderSeparator())
	s.WriteString(th.Help.Render(" " + v.ShortHelp()))
	return s.String()
}

// ShortHelp is the footer.
func (v *BeadsView) ShortHelp() string {
	switch {
	case v.phase == beadsNotInstalled, v.phase == beadsNotInitialized:
		return "i: set up  r: refresh"
	case v.showDetail:
		return "j/k: scroll  esc: back  r: refresh  v: bv"
	case v.runs.open:
		return "j/k: scroll  esc: back  a: flow  A: agent  r: refresh"
	case v.runs.focus:
		return "j/k: move  enter: run details  a: flow  A: agent  f: filter  r: refresh"
	}
	return "j/k: move  enter: details  f: filter  r: refresh  v: bv"
}

func (v *BeadsView) renderExplanation(lines ...string) string {
	th := theme.GetTheme()
	var s strings.Builder
	s.WriteString("\n")
	for i, line := range lines {
		style := th.MutedTextStyle
		if i == len(lines)-1 {
			style = th.DashboardAccentStyle
			s.WriteString("\n")
		}
		for _, wrapped := range wordWrap(line, max(v.width-2, 20)) {
			s.WriteString(style.Render(" "+wrapped) + "\n")
		}
	}
	return s.String()
}

func (v *BeadsView) renderOutput() string {
	var s strings.Builder
	lines := strings.Split(cleanText(v.output), "\n")
	if keep := max(v.height-beadsChromeLines, 3); len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	for _, line := range lines {
		s.WriteString(" " + clipRunes(line, max(v.width-2, 20)) + "\n")
	}
	return s.String()
}

func (v *BeadsView) renderRow(issue service.BeadsIssue, selected bool) string {
	th := theme.GetTheme()
	mark := " "
	if v.ready[beadKey(issue)] {
		mark = "★"
	}
	row := fmt.Sprintf("%s %-10s P%d  %-11s %-8s %s", mark, beadLine(issue.ID), issue.Priority,
		beadLine(issue.Status), beadLine(issue.IssueType), beadLine(issue.Title))
	suffix := ""
	if tag := issueRunTag(issue); tag != "" {
		suffix = "  " + tag
	}
	if issue.Repo != "" {
		suffix += "  (" + issue.Repo + ")"
	}
	row = clipRunes(row, max(v.width-len([]rune(suffix))-3, 20)) + suffix
	if selected {
		return th.SelectedBranchStyle.Render("> " + row)
	}
	return th.BranchStyle.Render("  " + row)
}

func (v *BeadsView) renderList() string {
	th := theme.GetTheme()
	if len(v.issues) == 0 {
		return "\n" + th.MutedTextStyle.Render(fmt.Sprintf(" No %s issues.", v.filter)) + "\n"
	}
	var s strings.Builder
	start, end := calcViewport(v.height, beadsChromeLines+v.runsSectionLines(), v.cursor, len(v.issues))
	for i := start; i < end; i++ {
		s.WriteString(v.renderRow(v.issues[i], i == v.cursor && !v.runs.focus) + "\n")
	}
	s.WriteString(th.MutedTextStyle.Render(" ★ = ready to start") + "\n")
	return s.String()
}

// detailLines is the whole detail pane, one entry per screen line.
func (v *BeadsView) detailLines() []string {
	if v.detail == nil {
		return nil
	}
	d, width := v.detail, max(v.width-4, 20)
	var out []string
	wrap := func(indent, text string) {
		for _, paragraph := range strings.Split(cleanText(text), "\n") {
			if strings.TrimSpace(paragraph) == "" {
				out = append(out, "")
				continue
			}
			for _, line := range wordWrap(paragraph, width-len(indent)) {
				out = append(out, indent+line)
			}
		}
	}
	section := func(title, body string) {
		if strings.TrimSpace(body) != "" {
			out = append(out, "", title)
			wrap("  ", body)
		}
	}
	wrap("", d.ID+" — "+d.Title)
	line := fmt.Sprintf("%s · P%d · %s", d.IssueType, d.Priority, d.Status)
	if d.Assignee != "" {
		line += " · " + d.Assignee
	}
	if d.Repo != "" {
		line += " · repo " + d.Repo
	}
	wrap("", line)
	if len(d.Labels) > 0 {
		wrap("", "labels: "+strings.Join(d.Labels, ", "))
	}
	section("Description", d.Description)
	section("Acceptance criteria", d.AcceptanceCriteria)
	section("Design", d.Design)
	section("Notes", d.Notes)

	out = append(out, "", "Dependencies")
	if len(d.Dependencies) == 0 {
		out = append(out, "  none")
	}
	for _, dep := range d.Dependencies {
		entry := dep.TargetID() + " (" + dep.Kind() + ")"
		if dep.Status != "" {
			entry += " " + dep.Status + " — " + dep.Title
		}
		wrap("  ", entry)
	}
	out = append(out, "", fmt.Sprintf("Comments (%d)", len(d.Comments)))
	for _, c := range d.Comments {
		wrap("  ", c.Author+":")
		wrap("    ", c.Text)
	}
	return out
}

func (v *BeadsView) detailHeight() int { return max(v.height-beadsChromeLines, 3) }

func (v *BeadsView) renderDetail() string {
	th := theme.GetTheme()
	switch {
	case v.detailErr != nil:
		return "\n" + th.DashboardErrorStyle.Render(" "+clipRunes(beadLine(v.detailErr.Error()), max(v.width-2, 20))) + "\n"
	case v.detail == nil:
		return "\n" + th.MutedTextStyle.Render(" Loading issue…") + "\n"
	}
	lines := v.detailLines()
	start := min(v.detailScroll, max(len(lines)-1, 0))
	end := min(start+v.detailHeight(), len(lines))
	var s strings.Builder
	for _, line := range lines[start:end] {
		s.WriteString(" " + line + "\n")
	}
	if end < len(lines) {
		s.WriteString(th.MutedTextStyle.Render(fmt.Sprintf(" … %d more lines (j)", len(lines)-end)) + "\n")
	}
	return s.String()
}

func (v *BeadsView) renderPicker() string {
	th := theme.GetTheme()
	var s strings.Builder
	s.WriteString(th.DashboardTitle.Render(" "+v.picker.title) + "\n\n")
	for i, label := range v.picker.labels {
		label = clipRunes(label, max(v.width-4, 20))
		if i == v.picker.cursor {
			s.WriteString(th.SelectedBranchStyle.Render("> "+label) + "\n")
			continue
		}
		s.WriteString(th.BranchStyle.Render("  "+label) + "\n")
	}
	s.WriteString("\n" + th.Help.Render(" j/k: move  enter: choose  esc: cancel"))
	return s.String()
}
