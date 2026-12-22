package screen

import (
	"os"
	"strings"
	"testing"
)

// styled reads a capture of Claude Code 2.1.356 taken with -e.
func styled(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/2.1.356/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSuggestedPromptIsEmpty(t *testing.T) {
	text := styled(t, "prompt-suggestion")
	if !strings.Contains(Plain(text), "add a paragraph saying hi") {
		t.Fatal("the fixture has no suggestion")
	}
	if s := Parse(text); s.Prompt == nil || s.Prompt.Text != "" || s.Busy {
		t.Fatalf("suggestion: %+v", s.Prompt)
	}
	if s := Parse(styled(t, "prompt-typed")); s.Prompt == nil || s.Prompt.Text != "typed by the owner" {
		t.Fatalf("typed: %+v", s.Prompt)
	}
	// Without styling the two can't be told apart, so it counts as typed.
	if s := Parse(Plain(text)); s.Prompt == nil || s.Prompt.Text == "" {
		t.Fatalf("plain: %+v", s.Prompt)
	}
	if s := Parse(styled(t, "prompt-busy")); s.Prompt == nil || s.Prompt.Text != "" || !s.Busy {
		t.Fatalf("busy: %+v busy %v", s.Prompt, s.Busy)
	}
}

func TestMode(t *testing.T) {
	for _, m := range []string{"manual", "accept", "plan", "auto"} {
		if s := Parse(styled(t, "mode-"+m)); s.Mode != m || s.Prompt == nil {
			t.Errorf("%s: read %q, prompt %+v", m, s.Mode, s.Prompt)
		}
	}
	if s := load(t, "prompt-typed"); s.Mode != "manual" {
		t.Errorf("2.1.308: %q", s.Mode)
	}
}

// Dialogs of 2.1.356 aren't recognised. They must not pass for a prompt box
// either, or text would be typed into them.
func TestNewDialogIsNoPrompt(t *testing.T) {
	for _, name := range []string{"question", "permission"} {
		if s := Parse(styled(t, name)); s.Prompt != nil || s.Mode != "" {
			t.Errorf("%s: prompt %+v mode %q", name, s.Prompt, s.Mode)
		}
	}
}

func TestStyles(t *testing.T) {
	for _, c := range []struct{ in, all, bright string }{
		{"a\x1b[2mb\x1b[0mc", "abc", "ac"},
		{"a\x1b[2mb\x1b[22mc", "abc", "ac"},
		{"a\x1b[38;2;2;2;2mb\x1b[39m", "ab", "ab"},
		{"a\x1b[38;5;2mb", "ab", "ab"},
		{"a\x1b[1;2mb\x1b[mc", "abc", "ac"},
		{"\x1b[2ma\nb\x1b[0mc", "a\nbc", "\nc"},
		{"\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\ x", "link x", "link x"},
		{"\x1b(Ba ❯\x1b", "a ❯", "a ❯"},
	} {
		all, bright := split(c.in)
		if a, b := strings.Join(all, "\n"), strings.Join(bright, "\n"); a != c.all || b != c.bright {
			t.Errorf("%q: all %q bright %q", c.in, a, b)
		}
	}
}
