package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// toBackground registers id as the background session that was from.
func (h *harness) toBackground(id, from string, pid int) int {
	h.t.Helper()
	h.spawn(pid)
	return h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{
		ID: id, PID: pid, Cwd: "/work/a", Mailbox: "/run/x.sock", Job: "job1", From: from,
	}}).Number
}

func TestSessionGoesToTheBackgroundAndBack(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("eeee0000", 100, "/work/z", "%0")
	if n := h.register("aaaa1111", 101, "/work/a", "%1"); n != 2 {
		t.Fatalf("number %d", n)
	}
	h.post("q1", "Which port?")
	h.expectPrefix(owner, "<b>❓ 2.1")
	h.tg.SendAt(owner, "private", "/mute 2", h.clock())
	h.tg.Next(t)

	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111", Moving: true})
	if l := h.list(); strings.Contains(l, "2 · a") {
		t.Fatalf("listed between two processes:\n%s", l)
	}
	// Its number isn't given away meanwhile.
	if n := h.register("cccc3333", 103, "/work/c", "%3"); n != 3 {
		t.Fatalf("a new session got %d", n)
	}
	if n := h.toBackground("bbbb2222", "aaaa1111", 102); n != 2 {
		t.Fatalf("number %d in the background", n)
	}
	l := h.list()
	if !strings.Contains(l, "2 · a · 💤 idle · 1❓ · 🌙 background · 🔕") || strings.Count(l, "· a ·") != 1 {
		t.Fatalf("list:\n%s", l)
	}

	// Brought back: stopped, then resumed in a terminal under the same ID.
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "bbbb2222", Moving: true})
	if n := h.register("bbbb2222", 104, "/work/a", "%4"); n != 2 {
		t.Fatalf("number %d in a terminal again", n)
	}
	if l := h.list(); !strings.Contains(l, "2 · a · 💤 idle · 1❓ · 🔕") {
		t.Fatalf("list:\n%s", l)
	}
	h.tg.Quiet(t, 100*time.Millisecond)
}

func TestBackgroundStartHeardBeforeTheEnd(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	if n := h.toBackground("bbbb2222", "aaaa1111", 102); n != 1 {
		t.Fatalf("number %d", n)
	}
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111", Moving: true})
	if l := h.list(); strings.Count(l, "· a ·") != 1 || !strings.Contains(l, "🌙") {
		t.Fatalf("list:\n%s", l)
	}
}

func TestOriginalSessionComesBack(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("eeee0000", 100, "/work/z", "%0")
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.toBackground("bbbb2222", "aaaa1111", 102)
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "bbbb2222", Moving: true})
	if n := h.register("aaaa1111", 103, "/work/a", "%1"); n != 2 {
		t.Fatalf("number %d", n)
	}
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111"})
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "eeee0000"})
	if n := h.register("bbbb2222", 104, "/work/a", "%1"); n != 2 {
		t.Fatalf("number %d after a resume", n)
	}
}

func TestMovingSessionThatNeverArrives(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.post("q1", "Which port?")
	ping := h.expectPrefix(owner, "<b>❓ 1.1")
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111", Moving: true})
	h.tg.Quiet(t, 100*time.Millisecond)
	h.advance(moveTime + time.Second)
	h.d.tick()
	if m := h.until("ended", func(m fake.Sent) bool { return strings.Contains(m.Text, "session ended") }); m.MessageID != ping.MessageID {
		t.Fatalf("%+v", m)
	}
	// Resumed later, it gets its number back, unless that is taken.
	h.register("cccc3333", 103, "/work/c", "%3")
	if n := h.register("aaaa1111", 104, "/work/a", "%1"); n != 2 {
		t.Fatalf("number %d while 1 is taken", n)
	}
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111"})
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "cccc3333"})
	if n := h.register("aaaa1111", 105, "/work/a", "%1"); n != 2 {
		t.Fatalf("number %d after a resume", n)
	}
}
