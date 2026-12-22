package drive

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/tmux"
)

var stubBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "stub")
	if err != nil {
		panic(err)
	}
	stubBin = filepath.Join(dir, "stubtui")
	if out, err := exec.Command("go", "build", "-o", stubBin, "./stubtui").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type stub struct {
	t    *testing.T
	pane tmux.Pane
	log  string
}

// startStub runs stubtui in a tmux server of its own, so the test never
// touches any other server.
func startStub(t *testing.T, mode string, spec any) *stub {
	t.Helper()
	if err := tmux.Check(); err != nil {
		t.Skip(err)
	}
	dir, err := os.MkdirTemp("", "drv")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "tmux.sock")
	log := filepath.Join(dir, "stub.jsonl")
	b, _ := json.Marshal(spec)
	tm := func(args ...string) ([]byte, error) {
		cmd := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		return cmd.CombinedOutput()
	}
	if out, err := tm("new-session", "-d", "-x", "120", "-y", "45", "-s", "stub", stubBin, log, mode, string(b)); err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() {
		tm("kill-server")
		os.RemoveAll(dir)
	})
	out, err := tm("display-message", "-p", "-t", "stub", "#{pane_id}")
	if err != nil {
		t.Fatalf("tmux display-message: %v %s", err, out)
	}
	s := &stub{t: t, pane: tmux.Pane{Socket: sock, ID: strings.TrimSpace(string(out))}, log: log}
	// Wait for the first frame.
	deadline := time.Now().Add(3 * time.Second)
	for {
		text, _ := s.pane.Capture()
		if strings.TrimSpace(text) != "" {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatal("stub drew nothing")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *stub) driver() *Driver {
	return &Driver{T: s.pane, Wait: 2 * time.Second, Poll: 30 * time.Millisecond}
}

func (s *stub) lines() []map[string]any {
	f, err := os.Open(s.log)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		json.Unmarshal(sc.Bytes(), &m)
		out = append(out, m)
	}
	return out
}

// outcome waits for the stub to log how its dialog ended.
func (s *stub) outcome() map[string]any {
	s.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, l := range s.lines() {
			if l["done"] == true {
				return l
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("the stub's dialog didn't end; log: %v", s.lines())
	return nil
}

// keys lists the keys the stub received.
func (s *stub) keys() []string {
	var k []string
	for _, l := range s.lines() {
		if key, ok := l["key"].(string); ok {
			k = append(k, key)
		}
	}
	return k
}

var bashPrompt = map[string]any{
	"title":   "Bash command",
	"body":    []string{"touch probe-file.txt"},
	"options": []string{"Yes", "Yes, and switch to auto mode", "No"},
}

func TestType(t *testing.T) {
	t.Run("one line", func(t *testing.T) {
		s := startStub(t, "prompt", nil)
		if err := s.driver().Type("[answer to 2.3] go with b"); err != nil {
			t.Fatal(err)
		}
		if out := s.outcome(); out["prompt"] != "[answer to 2.3] go with b" {
			t.Fatalf("outcome %v", out)
		}
	})
	t.Run("several lines", func(t *testing.T) {
		s := startStub(t, "prompt", nil)
		if err := s.driver().Type("first line\nsecond line"); err != nil {
			t.Fatal(err)
		}
		if out := s.outcome(); out["prompt"] != "first line\nsecond line" {
			t.Fatalf("outcome %v", out)
		}
	})
	t.Run("someone is typing", func(t *testing.T) {
		s := startStub(t, "prompt", nil)
		s.pane.Literal("half a thought")
		dr := s.driver()
		dr.Wait = 300 * time.Millisecond
		err := dr.Type("hello")
		if err == nil || !strings.Contains(err.Error(), "text being typed in the prompt") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a dialog is open", func(t *testing.T) {
		s := startStub(t, "permission", bashPrompt)
		dr := s.driver()
		dr.Wait = 300 * time.Millisecond
		if err := dr.Type("hello"); err == nil || !strings.Contains(err.Error(), "a dialog or something else") {
			t.Fatalf("got %v", err)
		}
		if k := s.keys(); len(k) != 0 {
			t.Fatalf("keys pressed: %q", k)
		}
	})
}

func TestInterruptThenType(t *testing.T) {
	s := startStub(t, "busy", nil)
	dr := s.driver()
	if err := dr.Interrupt(); err != nil {
		t.Fatal(err)
	}
	// Typed straight after Esc, the first letter would turn into Alt+N.
	if err := dr.Type("Never mind, say hi"); err != nil {
		t.Fatalf("%v (keys %q)", err, s.keys())
	}
	if out := s.outcome(); out["interrupted"] != true {
		t.Fatalf("first outcome %v", out)
	}
	var prompts []any
	for _, l := range s.lines() {
		if p, ok := l["prompt"]; ok {
			prompts = append(prompts, p)
		}
	}
	if len(prompts) != 1 || prompts[0] != "Never mind, say hi" {
		t.Fatalf("prompts %v (keys %q)", prompts, s.keys())
	}
}
