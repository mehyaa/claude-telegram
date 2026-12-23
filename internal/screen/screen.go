// Package screen reads a Claude Code terminal, as `tmux capture-pane -p`
// prints it, with -e or without, and tells what the prompt box holds and
// which mode is on.
//
// The layouts are the ones captured from Claude Code 2.1.308 and 2.1.356
// (testdata). Only the bottom of the screen is read: the prompt box is drawn
// there, and the scrollback above can quote anything. A dialog takes the
// prompt box's place, so no prompt box means nothing can be typed.
package screen

import (
	"regexp"
	"strings"
)

type Screen struct {
	Prompt *Prompt // nil when the prompt box isn't drawn, as while a dialog is open
	Busy   bool    // a turn is running ("esc to interrupt")
	Trust  *Trust  // set while Claude Code asks whether to trust the folder
	Mode   string  // the permission mode under the prompt box: manual, accept, plan, auto or bypass; empty when it isn't shown
}

// Prompt is the prompt box.
type Prompt struct {
	Text   string // what is typed; empty when nothing is
	Queued bool   // messages are waiting for the turn to end
}

const (
	nbsp = "\u00a0"
	// promptMark starts the prompt box's first line. Prompts echoed in the
	// scrollback use a plain space instead.
	promptMark = "❯" + nbsp
	// lookBack bounds how far above the bottom the prompt box may start.
	lookBack = 80
)

// Parse reads a screen.
func Parse(text string) Screen {
	raw, bright := split(strings.TrimRight(text, "\n"))
	lines := make([]string, len(raw))
	for i, l := range raw {
		raw[i] = strings.TrimRight(l, " ")
		lines[i] = strings.TrimRight(strings.ReplaceAll(l, nbsp, " "), " ")
	}
	last := len(lines) - 1
	for last >= 0 && lines[last] == "" {
		last--
	}
	if last < 0 {
		return Screen{}
	}
	lines, raw = lines[:last+1], raw[:last+1]
	floor := max(0, len(lines)-lookBack)

	var s Screen
	s.Prompt, s.Busy, s.Mode = parsePrompt(lines, raw, bright, floor)
	if s.Prompt == nil {
		s.Trust = parseTrust(lines)
	}
	return s
}

// isTopRule is a rule drawn from the first column, as the frames of dialogs
// and the prompt box are.
func isTopRule(l string) bool { return strings.HasPrefix(l, "──────────") }

func lastIndex(lines []string, floor int, match func(string) bool) int {
	for i := len(lines) - 1; i >= floor; i-- {
		if match(lines[i]) {
			return i
		}
	}
	return -1
}

// placeholders are drawn in the empty prompt box; nothing is typed.
var placeholders = map[string]bool{"Press up to edit queued messages": true}

// modeRE is the mode under the prompt box: "⏸ plan mode on (shift+tab to cycle)".
var modeRE = regexp.MustCompile(`^\s*(?:⏸|⏵⏵)\s+(manual mode|accept edits|plan mode|auto mode|bypass permissions) on\b`)

var modeNames = map[string]string{
	"manual mode": "manual", "accept edits": "accept", "plan mode": "plan", "auto mode": "auto", "bypass permissions": "bypass",
}

// parsePrompt reads the prompt box. bright is the screen without its dim
// text, so a prompt Claude Code suggests doesn't count as typed.
func parsePrompt(lines, raw, bright []string, floor int) (p *Prompt, busy bool, mode string) {
	bottom := lastIndex(lines, floor, isTopRule)
	if bottom < 1 {
		return nil, false, ""
	}
	for _, l := range lines[bottom+1:] {
		if strings.Contains(l, "esc to interrupt") {
			busy = true
		}
		if m := modeRE.FindStringSubmatch(l); m != nil {
			mode = modeNames[m[1]]
		}
	}
	top := lastIndex(lines[:bottom], floor, isTopRule)
	if top < 0 || !strings.HasPrefix(raw[top+1], promptMark) {
		return nil, busy, mode
	}
	p = &Prompt{Text: boxText(bright[top+1 : bottom])}
	if placeholders[boxText(raw[top+1:bottom])] {
		p.Queued, p.Text = true, ""
	}
	return p, busy, mode
}

// boxText joins the lines of the prompt box, without its mark and indent.
func boxText(lines []string) string {
	var b strings.Builder
	for i, l := range lines {
		l = strings.TrimRight(strings.ReplaceAll(l, nbsp, " "), " ")
		if i == 0 {
			l = strings.TrimPrefix(strings.TrimPrefix(l, "❯"), " ")
		} else {
			b.WriteString("\n")
			l = strings.TrimPrefix(l, "  ")
		}
		b.WriteString(l)
	}
	return strings.TrimSpace(b.String())
}
