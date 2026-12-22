package screen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures are real captures from Claude Code 2.1.308.
func load(t *testing.T, name string) Screen {
	t.Helper()
	b, err := os.ReadFile("testdata/2.1.308/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return Parse(string(b))
}

func TestPromptBox(t *testing.T) {
	for name, want := range map[string]Prompt{
		"q1-done":      {},
		"q5-queued":    {Queued: true},
		"prompt-typed": {Text: "Reply with just the two words you see on the next two lines, joined by a space.\nalpha\nbravo"},
	} {
		s := load(t, name)
		if s.Prompt == nil || *s.Prompt != want {
			t.Errorf("%s: prompt %+v, want %+v", name, s.Prompt, want)
		}
	}
	if s := load(t, "q5-queued"); !s.Busy {
		t.Error("q5-queued: a running turn should read as busy")
	}
	if s := load(t, "q1-done"); s.Busy {
		t.Error("q1-done: an idle session read as busy")
	}
	// While PreToolUse runs there's no dialog yet, only the prompt box.
	if s := load(t, "q1-wait"); s.Prompt == nil || !s.Busy {
		t.Errorf("q1-wait: %+v", s)
	}
}

// A dialog must not pass for a prompt box, or text would be typed into it.
func TestDialogIsNoPrompt(t *testing.T) {
	files, _ := filepath.Glob("testdata/2.1.308/*.txt")
	n := 0
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".txt")
		switch name {
		case "q1-done", "q1-wait", "q5-queued", "q5b-streaming", "prompt-typed":
			continue // no dialog on these
		}
		n++
		if s := load(t, name); s.Prompt != nil {
			t.Errorf("%s: prompt %+v", name, s.Prompt)
		}
	}
	if n < 20 {
		t.Fatalf("only %d dialogs in testdata", n)
	}
}
