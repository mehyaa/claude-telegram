package daemon

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
	"github.com/mehyaa/claude-telegram/internal/tmux"
)

var stubBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "stub")
	if err != nil {
		panic(err)
	}
	stubBin = filepath.Join(dir, "stubtui")
	if out, err := exec.Command("go", "build", "-o", stubBin, "../drive/stubtui").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// stub runs stubtui in a private tmux server and points the harness's
// sessions at it.
type stub struct {
	pane tmux.Pane
	log  string
}

func (h *harness) stub(mode string, spec any) *stub {
	h.t.Helper()
	if err := tmux.Check(); err != nil {
		h.t.Skip(err)
	}
	dir, err := os.MkdirTemp("", "tm")
	if err != nil {
		h.t.Fatal(err)
	}
	sock := filepath.Join(dir, "s")
	log := filepath.Join(dir, "stub.jsonl")
	b, _ := json.Marshal(spec)
	tm := func(args ...string) ([]byte, error) {
		cmd := exec.Command("tmux", append([]string{"-S", sock, "-f", "/dev/null"}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		return cmd.CombinedOutput()
	}
	if out, err := tm("new-session", "-d", "-x", "120", "-y", "45", "-s", "stub", stubBin, log, mode, string(b)); err != nil {
		h.t.Fatalf("tmux: %v %s", err, out)
	}
	h.t.Cleanup(func() {
		tm("kill-server")
		os.RemoveAll(dir)
	})
	out, err := tm("display-message", "-p", "-t", "stub", "#{pane_id}")
	if err != nil {
		h.t.Fatal(err)
	}
	h.tmuxSocket = sock
	st := &stub{pane: tmux.Pane{Socket: sock, ID: strings.TrimSpace(string(out))}, log: log}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if text, _ := st.pane.Capture(); strings.TrimSpace(text) != "" {
			return st
		}
		if time.Now().After(deadline) {
			h.t.Fatal("stub drew nothing")
		}
	}
}

func (st *stub) lines() []map[string]any {
	f, err := os.Open(st.log)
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

// outcome waits for the n-th outcome the stub logs (1-based).
func (st *stub) outcome(t *testing.T, n int) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		seen := 0
		for _, l := range st.lines() {
			if l["done"] == true {
				if seen++; seen == n {
					return l
				}
			}
		}
	}
	t.Fatalf("no outcome %d from the stub; log %v", n, st.lines())
	return nil
}

func (st *stub) keys() []string {
	var k []string
	for _, l := range st.lines() {
		if key, ok := l["key"].(string); ok {
			k = append(k, key)
		}
	}
	return k
}

// until reads the bot's messages until one satisfies ok.
func (h *harness) until(what string, ok func(fake.Sent) bool) fake.Sent {
	h.t.Helper()
	var seen []string
	for range 20 {
		m := h.tg.Next(h.t)
		if ok(m) {
			return m
		}
		seen = append(seen, m.Text)
	}
	h.t.Fatalf("no message %s; saw %q", what, seen)
	return fake.Sent{}
}

func hasPrefix(p string) func(fake.Sent) bool {
	return func(m fake.Sent) bool { return strings.HasPrefix(m.Text, p) }
}

// Typing needs an empty prompt box on the screen, not a checked version.
func TestTypingOnAnyVersion(t *testing.T) {
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) { c.DriveWait = 300 * time.Millisecond }
	h.start()
	st := h.stub("prompt", nil)
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: "/work/a", Pane: st.pane.ID, TmuxSocket: h.tmuxSocket, Version: "9.9.9"}})
	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	v := h.tg.Next(t)
	h.tg.Answered(t)
	if v.Buttons()["⏹ Interrupt"] == "" {
		t.Fatalf("%q %v", v.Text, v.Buttons())
	}
	h.tg.Send(owner, "hello there")
	h.expect("⌨️ Typed into 1 a.")
	if out := st.outcome(t, 1); out["prompt"] != "hello there" {
		t.Fatalf("stub got %v", out)
	}

	// Text the owner is typing there is left alone.
	if err := st.pane.Literal("half a thought"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	h.tg.Send(owner, "and this")
	if m := h.tg.Next(t); !strings.HasPrefix(m.Text, "Didn't type into 1 a: ") || !strings.Contains(m.Text, "half a thought") {
		t.Fatalf("%q", m.Text)
	}
	if text, _ := st.pane.Capture(); strings.Contains(text, "and this") {
		t.Fatalf("typed over the owner:\n%s", text)
	}
}

func TestPlainTextAndInterrupt(t *testing.T) {
	h := newHarness(t).paired().start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)

	h.tg.Send(owner, "hello there")
	h.expect("Pick a session first: /list, then tap one.")

	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Next(t)
	h.tg.Answered(t)
	h.tg.Send(owner, "hello there")
	h.expect("⌨️ Typed into 1 a.")
	if out := st.outcome(t, 1); out["prompt"] != "hello there" {
		t.Fatalf("stub got %v", out)
	}

	h.tg.Send(owner, "/interrupt 1 stop and say hi")
	h.expect("⏹ Esc, then ⌨️ typed into 1 a.")
	if out := st.outcome(t, 2); out["escape"] != true {
		t.Fatalf("stub got %v", out)
	}
	if out := st.outcome(t, 3); out["prompt"] != "stop and say hi" {
		t.Fatalf("stub got %v", out)
	}

	audit, _ := os.ReadFile(h.paths.AuditFile())
	for _, want := range []string{`"action":"type","session":"1 a","detail":"hello there"`, `"action":"interrupt"`, `"action":"keys"`} {
		if !strings.Contains(string(audit), want) {
			t.Errorf("audit log lacks %s:\n%s", want, audit)
		}
	}
}

func TestMailboxForSessionsOutsideTmux(t *testing.T) {
	h := newHarness(t).paired().start()
	sock := filepath.Join(filepath.Dir(h.paths.Socket), "mb.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, _ := bufio.NewReader(c).ReadString('\n')
		got <- line
	}()
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: "/work/a", Mailbox: sock, Version: "2.1.308"}})
	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Next(t)
	h.tg.Answered(t)
	h.tg.Send(owner, "status?")
	h.expect("📨 Sent to 1 a through the mailbox. It arrives as a message from another session, without your authority.")
	select {
	case line := <-got:
		if line != `{"message":{"content":"status?","role":"user"},"type":"user"}`+"\n" {
			t.Fatalf("mailbox got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nothing reached the mailbox")
	}
}

func TestPostQuestion(t *testing.T) {
	h := newHarness(t).paired().start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)
	detail, _ := json.Marshal(map[string]any{"question": "Use SQLite?", "options": []string{"yes", "no"}, "recommendation": "yes: one file"})
	// ctg mcp names the session by its process.
	resp := h.call(ipc.Request{Op: ipc.OpItemAdd, PID: 101, Item: &ipc.Item{Key: "post:1", Kind: ipc.KindPost, Summary: "Use SQLite?", Detail: detail}})
	if resp.Item != "1.1" {
		t.Fatalf("item %q", resp.Item)
	}
	ping := h.expect("<b>❓ 1.1 · a</b>\nUse SQLite?\n1. yes\n2. no\n➡️ yes: one file")
	if ping.Buttons()["yes"] == "" || ping.Buttons()["✅ Accept"] == "" || ping.Buttons()["✍️ Reply…"] == "" {
		t.Fatalf("%v", ping.Buttons())
	}
	h.tg.Tap(owner, ping.MessageID, "a:1.aaaa1111:1.1") // the view from /pending
	v := h.tg.Next(t)
	h.tg.Answered(t)
	if v.Text != "ctg\n\n<b>❓ 1.1 · a</b>\nUse SQLite?\n1. yes\n2. no\n➡️ yes: one file" {
		t.Fatalf("view %q", v.Text)
	}
	h.tg.Tap(owner, v.MessageID, v.Buttons()["yes"])
	h.tg.Answered(t)
	if out := st.outcome(t, 1); out["prompt"] != "[answer to 1.1] yes" {
		t.Fatalf("stub got %v", out)
	}
	// The prompt reaches UserPromptSubmit, which closes the item.
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "[answer to 1.1] yes"})
	h.until("closing 1.1", func(m fake.Sent) bool {
		return m.MessageID == ping.MessageID && m.Text == "✅ 1.1 · a · answered from Telegram: yes"
	})

	// Answered in the terminal instead: "1.2 no thanks".
	h.call(ipc.Request{Op: ipc.OpItemAdd, PID: 101, Item: &ipc.Item{Key: "post:2", Kind: ipc.KindPost, Summary: "Rename it?", Detail: detail}})
	// Closing 1.1 edited its open view as well as its ping.
	ping2 := h.until("pinging 1.2", hasPrefix("<b>❓ 1.2"))
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "1.2 no thanks"})
	h.until("closing 1.2", func(m fake.Sent) bool {
		return m.MessageID == ping2.MessageID && m.Text == "✅ 1.2 · a · answered in terminal: no thanks"
	})
}

func TestTranscriptClosesItems(t *testing.T) {
	h := newHarness(t).paired().start()
	path := filepath.Join(filepath.Dir(h.paths.Socket), "t.jsonl")
	os.WriteFile(path, []byte(`{"type":"system","subtype":"turn_duration"}`+"\n"), 0o600)
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: "/work/a", Pane: "%1", TmuxSocket: h.tmuxSocket, Transcript: path, Version: "2.1.308"}})
	h.d.watch() // starts following at the end of the file

	input := json.RawMessage(`{"command":"touch x.txt","description":"make x"}`)
	h.call(ipc.Request{Op: ipc.OpItemAdd, SessionID: "aaaa1111", Item: &ipc.Item{Key: ipc.PermKey("Bash", input), Kind: ipc.KindPermission, Tool: "Bash", Summary: "Bash: touch x.txt"}})
	ping := h.expectPrefix(owner, "🔐 1.1")
	h.call(ipc.Request{Op: ipc.OpItemAdd, SessionID: "aaaa1111", Item: &ipc.Item{Key: "toolu_q", Kind: ipc.KindQuestion, Summary: "Pick one"}})
	ping2 := h.expectPrefix(owner, "❓ 1.2")

	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	write := func(v any) {
		b, _ := json.Marshal(v)
		f.Write(append(b, '\n'))
	}
	write(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "toolu_b", "name": "Bash", "input": input}}}})
	write(map[string]any{"type": "user", "toolDenialKind": "user-rejected", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "toolu_b", "is_error": true, "content": "rejected"}}}})
	write(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}}})
	f.Close()
	h.d.watch()

	h.until("closing the denied prompt", func(m fake.Sent) bool {
		return m.MessageID == ping.MessageID && m.Text == "✅ 1.1 · a · denied in terminal"
	})
	h.until("closing the interrupted question", func(m fake.Sent) bool {
		return m.MessageID == ping2.MessageID && m.Text == "✅ 1.2 · a · interrupted in terminal"
	})

	// What happens while the daemon is restarting isn't lost.
	h.call(ipc.Request{Op: ipc.OpItemAdd, SessionID: "aaaa1111", Item: &ipc.Item{Key: "toolu_r", Kind: ipc.KindQuestion, Summary: "Again?"}})
	ping3 := h.until("pinging 1.3", hasPrefix("❓ 1.3"))
	h.stop()
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	write(map[string]any{"type": "user", "toolDenialKind": "user-rejected", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "toolu_r", "is_error": true, "content": "rejected"}}}})
	f.Close()
	h.start()
	h.d.watch()
	h.until("closing 1.3 after the restart", func(m fake.Sent) bool {
		return m.MessageID == ping3.MessageID && m.Text == "✅ 1.3 · a · cancelled in terminal"
	})
}
