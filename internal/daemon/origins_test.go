package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// twoSessions registers 1 a, which is selected, and 2 b, each with a prompt.
func (h *harness) twoSessions() (a, b *stub) {
	h.t.Helper()
	a = h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", a.pane.ID)
	b = h.stub("prompt", nil)
	h.register("bbbb2222", 102, "/work/b", b.pane.ID)
	h.tg.Send(owner, "/list")
	list := h.tg.Next(h.t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Next(h.t)
	h.tg.Answered(h.t)
	return a, b
}

// known waits until the bot has noted what its message msg is about, which a
// person can't be faster than.
func (h *harness) known(msg int64) int64 {
	for range 40 {
		if _, ok := h.d.origins.get(msg); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return msg
}

func (h *harness) answer(msg int64, text string) { h.tg.Reply(owner, h.known(msg), text) }

func (h *harness) idlePing(id, ping string) fake.Sent {
	h.t.Helper()
	h.setState(id, ipc.StateBusy, nil, nil)
	h.setState(id, ipc.StateIdle, nil, nil)
	return h.expect(ping)
}

func TestReplyGoesToTheSessionItRepliesTo(t *testing.T) {
	h := newHarness(t).paired().start()
	a, b := h.twoSessions()
	ping := h.idlePing("bbbb2222", "💤 2 · b")
	h.answer(ping.MessageID, "run the tests")
	typed := h.expect("⌨️ Typed into 2 b.")
	if out := b.outcome(t, 1); out["prompt"] != "run the tests" {
		t.Fatalf("typed %v", out)
	}
	// So does a reply to that, and session 1 is still the selected one.
	h.answer(typed.MessageID, "and again")
	h.expect("⌨️ Typed into 2 b.")
	b.outcome(t, 2)
	h.tg.Send(owner, "for the first")
	h.expect("⌨️ Typed into 1 a.")
	if out := a.outcome(t, 1); out["prompt"] != "for the first" {
		t.Fatalf("typed %v", out)
	}
}

func TestReplyAfterARestartAndAClear(t *testing.T) {
	h := newHarness(t).paired().start()
	_, b := h.twoSessions()
	ping := h.idlePing("bbbb2222", "💤 2 · b")
	h.stop()
	h.start()
	h.d.mu.Lock()
	h.d.rekey(h.d.byNum(2), "cccc3333")
	h.d.mu.Unlock()
	h.answer(ping.MessageID, "still there?")
	h.until("typing", hasPrefix("⌨️ Typed into 2 b."))
	b.outcome(t, 1)
}

func TestReplyToAnEndedSessionIsNotSent(t *testing.T) {
	h := newHarness(t).paired().start()
	_, b := h.twoSessions()
	ping := h.idlePing("bbbb2222", "💤 2 · b")
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "bbbb2222"})
	if n := h.register("dddd4444", 103, "/work/d", b.pane.ID); n != 2 {
		t.Fatalf("the new session is %d", n)
	}
	h.answer(ping.MessageID, "carry on")
	h.expect("The session that message is from has ended, so nothing was sent.")
	h.tg.ReplyFile(owner, h.known(ping.MessageID), "x.txt", []byte("x"), "look")
	h.expect("The session that message is from has ended, so nothing was sent.")
	// A list is about no session in particular.
	h.tg.Send(owner, "/help")
	help := h.tg.Next(t)
	h.answer(help.MessageID, "hello")
	h.expectPrefix(owner, "That message isn't about one session")
	time.Sleep(100 * time.Millisecond)
	if k := b.keys(); len(k) > 0 {
		t.Fatalf("typed %v", k)
	}
}

func TestReplyAnswersTheQuestion(t *testing.T) {
	h := newHarness(t).paired().start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)

	// Posted while Claude works.
	h.post("1", "Use SQLite?")
	ping := h.tg.Next(t)
	h.answer(ping.MessageID, "yes, one file")
	if out := st.outcome(t, 1); out["prompt"] != "[answer to 1.1] yes, one file" {
		t.Fatalf("typed %v", out)
	}
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "[answer to 1.1] yes, one file"})
	h.until("closing 1.1", hasPrefix("✅ 1.1 · a · answered from Telegram"))

	// The question a turn ends with.
	h.turnEnds("❓ **Q1** - **Name**: what should it be called?\n➡️ ctg.\n")
	card := h.until("the card", func(m fake.Sent) bool { return strings.Contains(m.Text, "Q1 Name") })
	h.answer(card.MessageID, "call it\nbridge")
	if out := st.outcome(t, 2); out["prompt"] != "Q1: call it bridge" {
		t.Fatalf("typed %v", out)
	}
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "Q1: call it bridge"})
	h.until("closing Q1", func(m fake.Sent) bool { return m.MessageID == card.MessageID && m.Keyboard == nil })

	// Several on one card: the text goes as it is.
	h.turnEnds(twoQuestions)
	card = h.until("the card", func(m fake.Sent) bool { return strings.Contains(m.Text, "Q16 Storage") })
	h.answer(card.MessageID, "whatever you like")
	h.until("a hint", hasPrefix("That message has several questions, so they stay open."))
	if out := st.outcome(t, 3); out["prompt"] != "whatever you like" {
		t.Fatalf("typed %v", out)
	}
	h.until("typing", hasPrefix("⌨️ Typed"))
	h.answer(card.MessageID, "Q16: Postgres")
	h.expect("⌨️ Typed into 1 a.")
}

func TestReplyToADialog(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	ask := h.dialog("AskUserQuestion", obj{"questions": []obj{{"question": "Which size?", "header": "Size", "options": []obj{{"label": "Small"}, {"label": "Large"}}}}}, "")
	ping := h.tg.Next(t)
	h.answer(ping.MessageID, "medium")
	if d := ask.decision(); d == nil || d["updatedInput"].(obj)["answers"].(obj)["Which size?"] != "medium" {
		t.Fatalf("decided %v", d)
	}

	// "Yes" is not enough for a permission.
	perm := h.dialog("Bash", obj{"command": "rm -r build"}, "")
	ping = h.until("the permission", hasPrefix("🔐"))
	h.answer(ping.MessageID, "yes")
	h.until("a hint", func(m fake.Sent) bool { return strings.Contains(m.Text, "needs a button, so your text was not sent") })
	perm.waits()
}

func TestReplyWhileAnAnswerIsAwaited(t *testing.T) {
	h := newHarness(t).paired().start()
	_, b := h.twoSessions()
	ping := h.idlePing("bbbb2222", "💤 2 · b")
	h.post("1", "Use SQLite?")
	q := h.tg.Next(t)
	h.tg.Tap(owner, q.MessageID, q.Buttons()["✍️ Reply…"])
	h.tg.Answered(t)
	prompt := h.expectPrefix(owner, "✍️ Type your answer to 1.1")

	h.answer(ping.MessageID, "for the second")
	h.until("typing", hasPrefix("⌨️ Typed into 2 b."))
	if out := b.outcome(t, 1); out["prompt"] != "for the second" {
		t.Fatalf("typed %v", out)
	}
	h.answer(prompt.MessageID, "yes")
	h.until("the answer", func(m fake.Sent) bool { return strings.Contains(m.Text, "1.1") && strings.Contains(m.Text, "yes") })
}

func TestReplyWithAFile(t *testing.T) {
	h := newHarness(t).paired().start()
	dir := t.TempDir()
	a := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", a.pane.ID)
	b := h.stub("prompt", nil)
	h.register("bbbb2222", 102, dir, b.pane.ID)
	ping := h.idlePing("bbbb2222", "💤 2 · "+filepath.Base(dir))
	h.tg.ReplyFile(owner, h.known(ping.MessageID), "notes.txt", []byte("hello"), "read this")
	h.until("typing", hasPrefix("⌨️ Typed into 2"))
	if out := b.outcome(t, 1); !strings.HasPrefix(out["prompt"].(string), "read this\n[attached: .ctg-uploads/") {
		t.Fatalf("typed %v", out)
	}
	if got, _ := os.ReadDir(filepath.Join(dir, ".ctg-uploads")); len(got) != 1 {
		t.Fatalf("uploads %v", got)
	}
}
