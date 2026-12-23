package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// openSession shows session aaaa1111's view.
func (h *harness) openSession() fake.Sent {
	h.t.Helper()
	h.tg.SendAt(owner, "private", "/list", h.clock())
	list := h.tg.Next(h.t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Answered(h.t)
	return h.tg.Next(h.t)
}

func TestBackgroundView(t *testing.T) {
	h := newHarness(t).paired().start()
	dir := filepath.Join(t.TempDir(), "tasks")
	os.MkdirAll(dir, 0o700)
	put := func(name, text string) { os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600) }
	put("sh1.output", "one\ntwo\nthree\nfour\n\x1b[32mfive\x1b[0m\n10%\r55%\r100% <done>\n")
	put("agent.jsonl", `{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"Looking around"}]}}`+"\n"+
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"make test"}}]}}`+"\n")
	os.Symlink(filepath.Join(dir, "agent.jsonl"), filepath.Join(dir, "ag1.output"))
	h.register("aaaa1111", 101, "/work/a", "%1")
	tasks := []ipc.Task{
		{ID: "sh1", Type: "shell", Command: "make watch"}, {ID: "ag1", Type: "subagent", Description: "Review <it>"},
		{ID: "mon", Type: "monitor", Description: "CI"}, {ID: "wf", Type: "workflow", Name: "audit"},
		{ID: "tm", Type: "teammate", Description: "Ana"}, {ID: "cl", Type: "cloud session", Description: "build"},
		{ID: "mc", Type: "MCP task", Description: "export"}, {ID: "../../x", Type: "something new", Description: "odd"},
	}
	crons := 0
	h.setState("aaaa1111", ipc.StateIdle, &tasks, &crons)
	h.d.mu.Lock()
	s := h.d.st.Sessions[0]
	s.Tasks[0].Out = filepath.Join(dir, "sh1.output") // the others are beside it
	h.d.mu.Unlock()
	h.advance(90 * time.Minute)

	v := h.openSession()
	if v.Buttons()["🧵 Background (8)"] != "bg:1.aaaa1111" {
		t.Fatalf("%v", v.Buttons())
	}
	h.tg.Tap(owner, v.MessageID, "bg:1.aaaa1111")
	h.tg.Answered(t)
	p := h.tg.Next(t)
	for _, want := range []string{
		"🐚 <b>make watch</b> · 1h30m\n<pre>two\nthree\nfour\nfive\n100% &lt;done&gt;</pre>",
		"🤖 <b>Review &lt;it&gt;</b> · 1h30m\n<pre>ran make test</pre>",
		"📡 <b>CI</b> · 1h30m\n<i>no output to show</i>", "🕸 <b>audit</b>", "👥 <b>Ana</b>",
	} {
		if !strings.Contains(p.Text, want) {
			t.Errorf("no %q in\n%s", want, p.Text)
		}
	}
	if strings.Contains(p.Text, "build") || p.MessageID != v.MessageID {
		t.Fatalf("page 1: %+v", p)
	}
	h.tg.Tap(owner, v.MessageID, p.Buttons()["More ›"])
	h.tg.Answered(t)
	p = h.tg.Next(t)
	for _, want := range []string{"☁️ <b>build</b>", "🔌 <b>export</b>", "🧵 <b>odd</b>"} {
		if !strings.Contains(p.Text, want) {
			t.Errorf("no %q in\n%s", want, p.Text)
		}
	}
	if b := p.Buttons(); b["More ›"] != "" || b["‹ Newer"] != "bg:1.aaaa1111:0" {
		t.Fatalf("page 2 has %v", b)
	}
	// They ended meanwhile.
	none := []ipc.Task{}
	h.setState("aaaa1111", ipc.StateIdle, &none, &crons)
	h.until("the idle ping", hasPrefix("💤"))
	h.tg.Tap(owner, v.MessageID, p.Buttons()["↻ Refresh"])
	h.tg.Answered(t)
	h.until("nothing", func(m fake.Sent) bool { return strings.Contains(m.Text, "Nothing is running.") })
}

func TestWhereTaskOutputIs(t *testing.T) {
	s := &session{Transcript: "/home/x/.claude/projects/-work-a/5cf925ad.jsonl"}
	want := filepath.Join(os.TempDir(), fmt.Sprintf("claude-%d", os.Getuid()), "-work-a/5cf925ad/tasks/b1.output")
	if got := s.taskOutput(bgTask{ID: "b1"}); got != want {
		t.Errorf("%s, want %s", got, want)
	}
	for _, id := range []string{"", "..", "../b1", "a/b"} {
		if got := s.taskOutput(bgTask{ID: id}); got != "" {
			t.Errorf("%q: %s", id, got)
		}
	}
}

func TestAgentOutputBesideTheTranscript(t *testing.T) {
	dir := t.TempDir()
	s := &session{Transcript: filepath.Join(dir, "5cf925ad.jsonl")}
	os.MkdirAll(filepath.Join(dir, "5cf925ad/subagents"), 0o700)
	os.WriteFile(filepath.Join(dir, "5cf925ad/subagents/agent-a1.jsonl"), []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"Done"}]}}`+"\n"), 0o600)
	if got := lastOutput(s.agentTranscript(bgTask{ID: "a1", Kind: "agent"})); got != "Done" {
		t.Errorf("%q", got)
	}
	if got := s.agentTranscript(bgTask{ID: "b1", Kind: "shell"}); got != "" {
		t.Errorf("a shell has %s", got)
	}
}

func TestArtifacts(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	const url = "https://claude.ai/artifact/AbCdEf12345"
	publish := func(updated bool, result any) {
		if result == nil {
			result = obj{"url": url, "title": "Home", "updated": updated}
		}
		h.hook("PostToolUse", obj{"tool_name": "Artifact", "tool_input": obj{"file_path": "/x/home.html"}, "tool_response": result})
	}
	publish(false, "files: not allowed")
	h.tg.Quiet(t, 100*time.Millisecond)
	publish(false, nil)
	ping := h.expectPrefix(owner, "🖼 1 · a published an artifact\nHome\n\nIt starts private")
	raw, _ := json.Marshal(ping.Keyboard)
	if !strings.Contains(string(raw), `{"text":"🖼 Open artifact","url":"`+url+`"}`) {
		t.Fatalf("%s", raw)
	}
	publish(true, nil)
	h.call(ipc.Request{Op: ipc.OpArtifact, SessionID: "aaaa1111", Artifact: &ipc.Artifact{URL: "https://example.com/artifact/x", New: true}})
	h.tg.Quiet(t, 100*time.Millisecond)
	raw, _ = json.Marshal(h.openSession().Keyboard)
	if strings.Count(string(raw), url) != 1 || strings.Contains(string(raw), "example.com") {
		t.Fatalf("the session view has %s", raw)
	}
}

func TestWakeUps(t *testing.T) {
	h := newHarness(t).paired()
	h.now = time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	h.start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.hook("Stop", obj{"background_tasks": []obj{}, "session_crons": []obj{
		{"id": "1", "schedule": "0 9 * * *", "recurring": true, "prompt": "morning\nreport"},
		{"id": "2", "schedule": "26 10 23 12 *", "recurring": false, "prompt": "check the build"},
		{"id": "3", "schedule": "nonsense", "recurring": true, "prompt": "x"},
		{"id": "4", "schedule": "*/30 * * * *", "recurring": true},
	}})
	h.expect("💤⏰ 1 · a")
	v := h.openSession()
	if want := "⏰ wakes 10:26 · check the build\n⏰ wakes 10:30, repeats\n⏰ wakes Dec 24 09:00, repeats · morning report\n… and 1 more"; !strings.Contains(v.Text, want) {
		t.Fatalf("no\n%s\nin\n%s", want, v.Text)
	}
	// Late, not a year off.
	h.advance(27 * time.Minute)
	if v := h.openSession(); !strings.Contains(v.Text, "⏰ wakes any moment · check the build\n⏰ wakes 10:30, repeats") {
		t.Fatalf("%s", v.Text)
	}
}
