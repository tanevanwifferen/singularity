package views

import tea "github.com/charmbracelet/bubbletea"

// handleKey dispatches a key: dialogs first, then the detail pane or the
// list.
func (v *BeadsView) handleKey(msg tea.KeyMsg) tea.Cmd {
	if handled, cmd := v.confirm.HandleKey(msg); handled {
		return cmd
	}
	if v.picker.visible {
		return v.handlePickerKey(msg)
	}
	v.flash = ""

	switch msg.String() {
	case "j", "down":
		v.move(1)
	case "k", "up":
		v.move(-1)
	case "enter":
		switch {
		case v.phase != beadsReady || v.showDetail || v.runs.open:
		case v.runs.focus:
			if r, ok := v.selectedRun(); ok {
				return v.openRun(r.ID)
			}
		default:
			return v.openDetail()
		}
	case "esc":
		v.showDetail, v.detail, v.output = false, nil, ""
		v.closeRun()
	case "a":
		return v.jumpToFlow()
	case "A":
		return v.jumpToAgent()
	case "r":
		v.output = ""
		cmds := []tea.Cmd{v.load(true)}
		if v.showDetail {
			cmds = append(cmds, v.openDetail())
		}
		if v.runs.open {
			cmds = append(cmds, v.openRun(v.runs.runID))
		}
		return tea.Batch(cmds...)
	case "f":
		v.filter = (v.filter + 1) % beadsFilterCount
		v.cursor, v.showDetail, v.detail = 0, false, nil
		v.runs.focus, v.runs.cursor = false, 0
		v.closeRun()
		v.issues = nil
		return v.load(false)
	case "v":
		return v.openViewer()
	case "i":
		return v.offerAction()
	}
	return nil
}

// move moves the list cursor, or scrolls the detail pane when it is open.
func (v *BeadsView) move(delta int) {
	switch {
	case v.runs.open:
		last := max(len(v.runDetailLines())-v.detailHeight(), 0)
		v.runs.scroll = max(min(v.runs.scroll+delta, last), 0)
	case v.showDetail:
		last := max(len(v.detailLines())-v.detailHeight(), 0)
		v.detailScroll = max(min(v.detailScroll+delta, last), 0)
	default:
		v.moveInList(delta)
	}
}

func (v *BeadsView) openPicker(title string, labels []string, choose func(int) tea.Cmd) {
	v.picker = beadsPicker{title: title, labels: labels, choose: choose, visible: true}
}

func (v *BeadsView) handlePickerKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "j", "down":
		v.picker.cursor = min(v.picker.cursor+1, len(v.picker.labels)-1)
	case "k", "up":
		v.picker.cursor = max(v.picker.cursor-1, 0)
	case "esc", "q", "n":
		v.picker = beadsPicker{}
	case "enter":
		choose, i := v.picker.choose, v.picker.cursor
		v.picker = beadsPicker{}
		return choose(i)
	}
	return nil
}
