package drive

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// modeTerm is a prompt whose mode Shift+Tab switches.
type modeTerm struct {
	screen  string
	modes   []string // the first is on
	presses int
}

func (m *modeTerm) Capture() (string, error) {
	return strings.Replace(m.screen, "manual mode on", m.modes[0], 1), nil
}

func (m *modeTerm) Keys(keys ...string) error {
	for _, k := range keys {
		if k == "BTab" {
			m.presses++
			m.modes = append(m.modes[1:], m.modes[0])
		}
	}
	return nil
}
func (m *modeTerm) Literal(string) error { return errors.New("typed") }
func (m *modeTerm) Paste(string) error   { return errors.New("pasted") }

func TestMode(t *testing.T) {
	b, err := os.ReadFile("../screen/testdata/2.1.356/mode-manual.txt")
	if err != nil {
		t.Fatal(err)
	}
	const manual, accept, plan, auto, bypass = "manual mode on", "accept edits on", "plan mode on", "auto mode on", "bypass permissions on"
	for _, c := range []struct {
		name    string
		modes   []string
		want    string
		presses int
		end     string
		err     string
	}{
		{"one press", []string{manual, accept, plan, auto}, "accept", 1, accept, ""},
		{"already there", []string{plan, auto, manual, accept}, "plan", 0, plan, ""},
		{"through auto", []string{plan, auto, manual, accept}, "manual", 2, manual, ""},
		{"no auto on this account", []string{plan, manual, accept}, "manual", 1, manual, ""},
		{"bypass in the cycle", []string{plan, bypass, auto, manual, accept}, "manual", 3, manual, ""},
		{"never comes up", []string{accept, auto}, "plan", 6, accept, "plan mode didn't come up; it is in accept mode now"},
		{"never comes up, auto last", []string{auto, manual, accept}, "plan", 7, manual, "plan mode didn't come up; it is in manual mode now"},
		{"no mode shown", []string{"? for shortcuts"}, "plan", 0, "? for shortcuts", "doesn't name the mode"},
	} {
		term := &modeTerm{screen: string(b), modes: c.modes}
		dr := &Driver{T: term, Wait: 50 * time.Millisecond, Poll: time.Millisecond}
		err := dr.Mode(c.want, func(string) error { return nil })
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.err)
		}
		if term.presses != c.presses || term.modes[0] != c.end {
			t.Errorf("%s: %d presses to %q, want %d to %q", c.name, term.presses, term.modes[0], c.presses, c.end)
		}
	}

	term := &modeTerm{screen: string(b), modes: []string{plan, auto, manual, accept}}
	dr := &Driver{T: term, Wait: 50 * time.Millisecond, Poll: time.Millisecond}
	no := errors.New("no")
	if err := dr.Mode("manual", func(from string) error {
		if from != "plan" {
			t.Errorf("from %q", from)
		}
		return no
	}); err != no || term.presses != 0 {
		t.Fatalf("refused: %v, %d presses", err, term.presses)
	}
}
