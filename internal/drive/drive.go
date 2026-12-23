// Package drive types prompts, switches the mode and interrupts turns, by
// pressing keys in Claude Code's terminal.
//
// Before every key it reads the screen and checks that it shows what the
// next key expects, retrying for a few seconds while the terminal redraws.
// When the screen doesn't match it stops without pressing anything more and
// says why (docs/adr/0001-tmux-keystrokes-are-owner-authority.md). Dialogs
// aren't answered here but through their hook
// (docs/adr/0007-dialogs-are-answered-by-their-hook.md).
package drive

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/screen"
)

// Terminal is the pane being driven. tmux.Pane is one.
type Terminal interface {
	Capture() (string, error)
	Keys(keys ...string) error
	Literal(text string) error
	Paste(text string) error
}

type Driver struct {
	T    Terminal
	Wait time.Duration // how long a check may retry; 5 s by default
	Poll time.Duration // how often it looks; 150 ms by default
	// Pressed, if set, hears every key or text sent, for the audit log.
	Pressed func(what string)
	sent    bool
}

// MismatchError means the screen didn't show what the next key needed.
type MismatchError struct {
	Want string // what was expected
	Saw  string // what the screen showed instead
	Sent bool   // whether any key had been pressed already
	// Prompt says whether the screen had a prompt box.
	Prompt bool
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("the screen shows %s, not %s", e.Saw, e.Want)
}

func (dr *Driver) wait() time.Duration {
	if dr.Wait > 0 {
		return dr.Wait
	}
	return 5 * time.Second
}

func (dr *Driver) poll() time.Duration {
	if dr.Poll > 0 {
		return dr.Poll
	}
	return 150 * time.Millisecond
}

// await reads the screen until check accepts it, for up to Wait. check
// returns "" when the screen is right, or else what it shows instead.
func (dr *Driver) await(want string, check func(screen.Screen) string) (screen.Screen, error) {
	deadline := time.Now().Add(dr.wait())
	for {
		text, err := dr.T.Capture()
		if err != nil {
			return screen.Screen{}, err
		}
		s := screen.Parse(text)
		saw := check(s)
		if saw == "" {
			return s, nil
		}
		if time.Now().After(deadline) {
			return s, &MismatchError{Want: want, Saw: saw, Sent: dr.sent, Prompt: s.Prompt != nil}
		}
		time.Sleep(dr.poll())
	}
}

func (dr *Driver) keys(keys ...string) error {
	dr.sent = true
	if dr.Pressed != nil {
		dr.Pressed("keys " + strings.Join(keys, " "))
	}
	return dr.T.Keys(keys...)
}

func (dr *Driver) literal(text string) error {
	dr.sent = true
	if dr.Pressed != nil {
		dr.Pressed(fmt.Sprintf("text %q", text))
	}
	return dr.T.Literal(text)
}

func (dr *Driver) paste(text string) error {
	dr.sent = true
	if dr.Pressed != nil {
		dr.Pressed(fmt.Sprintf("paste %d chars", len(text)))
	}
	return dr.T.Paste(text)
}

func describe(s screen.Screen) string {
	switch {
	case s.Prompt != nil && s.Prompt.Text != "":
		return fmt.Sprintf("text being typed in the prompt (%q)", clip(s.Prompt.Text))
	case s.Prompt != nil:
		return "an empty prompt"
	default:
		return "a dialog or something else without a prompt"
	}
}

func clip(s string) string {
	if r := []rune(s); len(r) > 40 {
		return string(r[:39]) + "…"
	}
	return s
}

func norm(s string) string { return strings.Join(strings.Fields(s), " ") }

// Type types a prompt and sends it. It refuses while a dialog is open or
// someone is typing in the terminal. Claude Code holds the prompt if a turn
// is running (Q5).
func (dr *Driver) Type(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("nothing to type")
	}
	if _, err := dr.await("an empty prompt", emptyPrompt); err != nil {
		return err
	}
	var err error
	if strings.Contains(text, "\n") {
		err = dr.paste(text)
	} else {
		err = dr.literal(text)
	}
	if err != nil {
		return err
	}
	if _, err := dr.await("the text in the prompt", func(s screen.Screen) string {
		if s.Prompt == nil {
			return describe(s)
		}
		if norm(s.Prompt.Text) != norm(text) && !strings.Contains(s.Prompt.Text, "[Pasted text") {
			return fmt.Sprintf("other text in the prompt (%q)", clip(s.Prompt.Text))
		}
		return ""
	}); err != nil {
		return err
	}
	if err := dr.keys("Enter"); err != nil {
		return err
	}
	_, err = dr.await("the prompt sent", func(s screen.Screen) string {
		if s.Prompt != nil && s.Prompt.Text != "" {
			return "the text still in the prompt"
		}
		return ""
	})
	return err
}

// escPause follows Esc: a key sent sooner reaches Claude Code as Alt+key,
// which the step-3 live probe saw eat the first letter of the text.
const escPause = 300 * time.Millisecond

// modeCycle bounds the Shift+Tab presses: manual, accept edits, plan, auto,
// bypass, and one to spare.
const modeCycle = 6

// Mode presses Shift+Tab until the line under the prompt box shows want
// (Q85). It reads the mode before the first press and after each one, so
// where it starts and where it lands come from the screen. ready decides,
// from the mode it starts in, whether to go ahead. When want doesn't come up
// it doesn't leave the session in auto or bypass (ADR 0003).
func (dr *Driver) Mode(want string, ready func(from string) error) error {
	s, err := dr.await("the mode under the prompt", noMode)
	if err != nil {
		return err
	}
	if err := ready(s.Mode); err != nil {
		return err
	}
	for i := 0; s.Mode != want; i++ {
		if i >= modeCycle && s.Mode != "auto" && s.Mode != "bypass" || i >= 2*modeCycle {
			return fmt.Errorf("%s mode didn't come up; it is in %s mode now", want, s.Mode)
		}
		was := s.Mode
		if err := dr.keys("BTab"); err != nil {
			return err
		}
		if s, err = dr.await("the next mode", func(s screen.Screen) string {
			if saw := noMode(s); saw != "" {
				return saw
			}
			if s.Mode == was {
				return "the same mode"
			}
			return ""
		}); err != nil {
			return err
		}
	}
	return nil
}

func noMode(s screen.Screen) string {
	switch {
	case s.Prompt == nil:
		return describe(s)
	case s.Mode == "":
		return "a prompt that doesn't name the mode"
	}
	return ""
}

// Slash types a slash command and Enter. Like Type, it wants an empty prompt
// box on the screen first: in a dialog, Enter would answer it.
func (dr *Driver) Slash(cmd string) error {
	if _, err := dr.await("an empty prompt", emptyPrompt); err != nil {
		return err
	}
	if err := dr.T.Literal(cmd); err != nil {
		return err
	}
	if dr.Pressed != nil {
		dr.Pressed(cmd)
	}
	dr.sent = true
	return dr.keys("Enter")
}

func emptyPrompt(s screen.Screen) string {
	if s.Prompt == nil || s.Prompt.Text != "" {
		return describe(s)
	}
	return ""
}

// Trust answers Yes when Claude Code asks whether to trust folder. No is
// marked at first, so Enter waits until Yes is.
func (dr *Driver) Trust(folder string) error {
	asks := func(yes bool) func(screen.Screen) string {
		return func(s screen.Screen) string {
			switch {
			case s.Trust == nil:
				return "something other than that question"
			case s.Trust.Folder != folder:
				return "the question for " + s.Trust.Folder
			case yes && !s.Trust.Yes:
				return "No marked"
			}
			return ""
		}
	}
	s, err := dr.await("the question whether to trust "+folder, asks(false))
	if err != nil {
		return err
	}
	if !s.Trust.Yes {
		if err := dr.keys("Down"); err != nil {
			return err
		}
		if _, err := dr.await("Yes marked", asks(true)); err != nil {
			return err
		}
	}
	if err := dr.keys("Enter"); err != nil {
		return err
	}
	_, err = dr.await("the question gone", func(s screen.Screen) string {
		if s.Trust != nil {
			return "it still"
		}
		return ""
	})
	return err
}

// Interrupt presses Esc once, which stops a running turn (Q5), and waits
// until the turn has stopped. It also cancels an open dialog.
func (dr *Driver) Interrupt() error {
	if err := dr.keys("Escape"); err != nil {
		return err
	}
	time.Sleep(escPause)
	_, err := dr.await("the turn stopped", func(s screen.Screen) string {
		if s.Busy {
			return "the turn still running"
		}
		return ""
	})
	return err
}
