package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/drive"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// pictured is a pane that shows a fixed screen.
type pictured struct {
	drive.Terminal
	screen string
}

func (p *pictured) Capture() (string, error) { return p.screen, nil }

const (
	rule       = "────────────────────"
	promptBox  = rule + "\n❯\u00a0\n" + rule + "\n  ⏸ manual mode on"
	openDialog = rule + "\n Bash command\n\n   make\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
)

// version registers session aaaa1111 on a Claude Code version.
func (h *harness) version(v, pane, transcript string) {
	h.t.Helper()
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{
		ID: "aaaa1111", PID: 101, Cwd: "/work/a", Pane: pane, TmuxSocket: h.tmuxSocket, Version: v, Transcript: transcript,
	}})
}

// answerDialog opens a dialog, answers it from Telegram and returns its view.
// Claude Code's side is left to the test.
func (h *harness) answerDialog(tool string, input obj, label string) fake.Sent {
	h.t.Helper()
	q := h.dialog(tool, input, "")
	ping := h.until("pinging", func(m fake.Sent) bool { return m.Buttons()["Answer"] != "" })
	v := h.open(ping)
	h.tg.Tap(owner, v.MessageID, v.Buttons()[label])
	h.tg.Answered(h.t)
	h.until("saying it was sent", hasPrefix("📤 "))
	q.decision()
	return v
}

func (h *harness) state(version, path string) string {
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	return h.d.st.Claude[version][path]
}

func (h *harness) status() string {
	h.t.Helper()
	h.tg.Send(owner, "/status")
	return h.until("status", func(m fake.Sent) bool { return strings.Contains(m.Text, "🩺 Status") }).Text
}

// quiet checks that nothing more than an answer to /list was sent.
func (h *harness) quiet() {
	h.t.Helper()
	h.tg.Send(owner, "/dismiss 9.9")
	h.expect("No pending item 9.9.")
}

func size(q string) obj {
	return obj{"questions": []obj{{"question": q, "header": "Size", "options": []obj{{"label": "Small"}, {"label": "Large"}}}}}
}

func TestIgnoredAnswersAreReportedOnce(t *testing.T) {
	const what = "it doesn't act on answers to questions from Telegram"
	h := newHarness(t).paired().start()
	h.version("9.9.9", "%1", "")
	for i, q := range []string{"Which size?", "Which one now?"} {
		v := h.answerDialog("AskUserQuestion", size(q), "Large")
		h.d.tick()
		h.quiet() // it has some time
		h.advance(actIn)
		h.d.tick()
		m := h.tg.Next(t)
		if m.MessageID != v.MessageID || !strings.Contains(m.Text, "Answer in the terminal: Claude Code didn't act on the answer from Telegram.") || m.Buttons()["📺 Screen"] == "" {
			t.Fatalf("%q %v", m.Text, m.Buttons())
		}
		if i == 0 {
			h.expect("⚠️ ctg may not work fully with Claude Code 9.9.9: " + what + ". Answer them in the terminal or with 📺 Screen. /status shows this until it works.")
		}
		h.advance(actIn)
		h.d.tick()
		h.quiet()
	}
	if s := h.status(); !strings.Contains(s, "⚠️ 9.9.9: "+what+"\n") {
		t.Fatalf("%s", s)
	}

	// It survives a restart, and goes once an answer has worked.
	h.stop()
	h.start()
	if s := h.status(); !strings.Contains(s, what) {
		t.Fatalf("%s", s)
	}
	in := size("And this?")
	h.hook("PreToolUse", obj{"tool_name": "AskUserQuestion", "tool_input": in, "tool_use_id": "toolu_3"})
	h.answerDialog("AskUserQuestion", in, "Small")
	h.call(ipc.Request{Op: ipc.OpItemDone, SessionID: "aaaa1111", Key: "toolu_3", Note: "answered: x"})
	h.until("closing it", hasPrefix("✅ 1.3"))
	if s := h.status(); strings.Contains(s, what) {
		t.Fatalf("%s", s)
	}
}

func TestDialogsNoHookJoins(t *testing.T) {
	h := newHarness(t).paired().start()
	h.version("9.9.9", "%1", "")
	h.advance(time.Second)
	for _, id := range []string{"toolu_1", "toolu_2"} {
		h.hook("PreToolUse", obj{"tool_name": "AskUserQuestion", "tool_input": size("Q " + id), "tool_use_id": id})
		h.tg.Next(t)
		h.advance(actIn)
		h.d.tick()
		h.d.tick()
	}
	h.expectPrefix(owner, "⚠️ ctg may not work fully with Claude Code 9.9.9: it opens questions that ctg can't answer.")
	h.quiet()
}

// The result of an allowed command comes when it ends, so the screen says
// whether its dialog closed.
func TestAllowedCommandStillRunning(t *testing.T) {
	pane := &pictured{screen: promptBox}
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) { c.Terminal = func(string, string) drive.Terminal { return pane } }
	h.start()
	h.version("9.9.9", "%1", "")
	h.answerDialog("Bash", obj{"command": "make"}, "✅ Allow once")
	h.advance(actIn)
	h.d.tick()
	for end := time.Now().Add(3 * time.Second); h.state("9.9.9", ipc.KindPermission) != works; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not seen to work")
		}
	}
	h.quiet()

	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111"})
	h.version("9.9.10", "%1", "")
	pane.screen = openDialog
	for i, cmd := range []string{"make a", "make b"} {
		h.answerDialog("Bash", obj{"command": cmd}, "✅ Allow once")
		h.advance(actIn)
		h.d.tick()
		m := h.until("giving it back", func(m fake.Sent) bool { return strings.Contains(m.Text, "didn't act on the answer") })
		h.tg.Tap(owner, m.MessageID, m.Buttons()["✖ Dismiss"])
		h.tg.Answered(t)
		if i == 1 {
			h.until("naming the version", hasPrefix("⚠️ ctg may not work fully with Claude Code 9.9.10: it doesn't act on answers to permission prompts"))
		}
	}
}

func TestTypingThatStopsWorking(t *testing.T) {
	pane := &pictured{screen: "something new"}
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) {
		c.DriveWait = 20 * time.Millisecond
		c.Terminal = func(string, string) drive.Terminal { return pane }
	}
	h.start()
	h.version("9.9.9", "%1", "")
	h.d.mu.Lock()
	h.d.st.Selected = "aaaa1111"
	h.d.mu.Unlock()
	const broken = "⚠️ ctg may not work fully with Claude Code 9.9.9: text from Telegram can't be typed into it."
	send := func(want ...string) {
		t.Helper()
		h.tg.Send(owner, "hello")
		for _, w := range want {
			h.expectPrefix(owner, w)
		}
		h.quiet()
	}
	send("Didn't type")
	pane.screen = strings.Replace(promptBox, "❯\u00a0", "❯\u00a0half a thought", 1)
	send("Didn't type") // the owner's own text is no fault
	pane.screen = "something new"
	send(broken, "Didn't type")
	send("Didn't type")
}

func TestTranscriptThatChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	turn := func(lines ...string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(strings.Join(lines, "\n") + "\n")
		f.Close()
	}
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) { c.WatchEvery = time.Hour }
	h.start()
	stop := func() {
		h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateIdle})
		h.d.watch()
		h.advance(turnIn)
		h.d.tick()
	}
	const reply = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Done."}]}}`
	const end = `{"type":"system","subtype":"turn_duration"}`

	h.version("9.9.9", "%1", path)
	h.d.watch()
	for range 4 {
		turn(reply, end)
		stop()
	}
	if got := h.state("9.9.9", pathTranscript); got != works {
		t.Fatalf("%q", got)
	}

	h.version("9.9.10", "%1", path)
	for range 4 {
		turn(reply, `{"type":"system","subtype":"turn_over"}`)
		stop()
	}
	h.until("naming the version", hasPrefix("⚠️ ctg may not work fully with Claude Code 9.9.10: its transcript isn't written as expected."))
	if got := h.state("9.9.10", pathTranscript); got == works || got == "" {
		t.Fatalf("%q", got)
	}
}
