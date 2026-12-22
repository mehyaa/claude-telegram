package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

const twoQuestions = "Two things.\n\n" +
	"❓ **Q16** - **Storage**: SQLite or Postgres?\n➡️ SQLite: one file.\n\n" +
	"❓ **Q17** - **Name**: what should the binary be called?\n➡️ ctg.\n"

func (h *harness) turnEnds(reply string) {
	h.t.Helper()
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateIdle, Reply: reply})
}

func TestQuestionBlocks(t *testing.T) {
	h := newHarness(t).paired().start()
	// The sent prompt stays on screen a while, so UserPromptSubmit arrives
	// before the driver has seen it go, as in the live probe.
	st := h.stub("slowprompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)

	h.turnEnds(twoQuestions)
	p16 := h.expect("❓ 1.1 · a · Q16 Storage: SQLite or Postgres?")
	p17 := h.expect("❓ 1.2 · a · Q17 Name: what should the binary be called?")
	if p16.Buttons()["✅ Accept"] != "ba:1.aaaa1111:1.1" || p16.Buttons()["✍️ Reply…"] != "br:1.aaaa1111:1.1" {
		t.Fatalf("ping buttons %v", p16.Buttons())
	}

	// Accept on the ping.
	h.tg.Tap(owner, p16.MessageID, p16.Buttons()["✅ Accept"])
	if toast := h.tg.Answered(t); toast != "Accepted Q16" {
		t.Fatalf("toast %q", toast)
	}
	status := h.expect("📝 1 a · answers to send\nQ16: As you recommended.\nQ17: (none yet)")
	if status.Buttons()["📤 Send 1 answer"] != "bs:1.aaaa1111" {
		t.Fatalf("status buttons %v", status.Buttons())
	}

	// Reply with text; the status comes again below it.
	h.tg.Tap(owner, p17.MessageID, p17.Buttons()["✍️ Reply…"])
	h.tg.Answered(t)
	h.expect("✍️ Type your answer to Q17. /cancel to stop.")
	h.tg.Send(owner, "call it ctg,\nshort and plain")
	old := h.tg.Next(t)
	if old.MessageID != status.MessageID || old.Keyboard != nil {
		t.Fatalf("the old status should lose its button: %+v", old)
	}
	status = h.expect("📝 1 a · answers to send\nQ16: As you recommended.\nQ17: call it ctg, short and plain")

	// Send types them as one message.
	h.tg.Tap(owner, status.MessageID, status.Buttons()["📤 Send 2 answers"])
	h.tg.Answered(t)
	if out := st.outcome(t, 1); out["prompt"] != "Q16: As you recommended.\nQ17: call it ctg, short and plain" {
		t.Fatalf("typed %v", out)
	}
	// UserPromptSubmit closes both, as live, while the driver may still be
	// checking the screen.
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "Q16: As you recommended.\nQ17: call it ctg, short and plain"})
	var sentNote bool
	for !sentNote {
		m := h.tg.Next(t)
		switch {
		// An edit of the status, or a new message if Send came before the
		// status message's ID was in.
		case strings.HasPrefix(m.Text, "📤 2 answers sent to 1 a:"):
			if m.Keyboard != nil {
				t.Fatalf("status keeps buttons: %+v", m)
			}
			sentNote = true
		case m.MessageID == p16.MessageID && m.Text != "✅ 1.1 · a · answered from Telegram: As you recommended.",
			m.MessageID == p17.MessageID && m.Text != "✅ 1.2 · a · answered from Telegram: call it ctg, short and plain":
			t.Fatalf("ping closed as %q", m.Text)
		}
	}
}

func TestQuestionsStayOpen(t *testing.T) {
	h := newHarness(t).paired().start()
	path := filepath.Join(filepath.Dir(h.paths.Socket), "t.jsonl")
	line := func(l string) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(l + "\n")
		f.Close()
	}
	line(`{"type":"system","subtype":"turn_duration"}`)
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: "/work/a", Pane: "%1", TmuxSocket: h.tmuxSocket, Transcript: path, Version: "2.1.308"}})
	h.d.watch() // starts following at the end of the file
	h.turnEnds(twoQuestions)
	h.expectPrefix(owner, "❓ 1.1")
	h.expectPrefix(owner, "❓ 1.2")
	h.call(ipc.Request{Op: ipc.OpItemAdd, SessionID: "aaaa1111", Item: &ipc.Item{
		Key: "post:test", Kind: ipc.KindPost, Summary: "Commit this?", Detail: []byte(`{"question":"Commit this?"}`),
	}})
	h.expectPrefix(owner, "❓ 1.3")

	// A turn's end arrives twice, from the Stop hook and from the transcript.
	// Then a background task starts a turn, which asks nothing, and the owner
	// says something else.
	h.turnEnds("Asked.")
	line(`{"type":"system","subtype":"turn_duration"}`)
	h.d.watch()
	for _, p := range []string{"<task-notification>\nQ16: done\n</task-notification>", "how is it going?"} {
		h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: p})
		h.advance(2 * time.Minute)
		h.turnEnds("Nothing to ask.")
		line(`{"type":"system","subtype":"turn_duration"}`)
		h.d.watch()
		h.expect("💤 1 · a · ❓ 3 waiting")
	}
	// One is asked again, reworded: the same item, and no second ping.
	h.turnEnds("Still open:\n❓ **Q17** - **Name**: ctg or cctg?\n➡️ ctg.")
	h.tg.Quiet(t, 200*time.Millisecond)
	h.tg.Send(owner, "/pending")
	h.expect("ctg\n\n❓ 1.1 · a · Q16 Storage: SQLite or Postgres? · 4m ago\n❓ 1.2 · a · Q17 Name: ctg or cctg? · 4m ago\n❓ 1.3 · a · Commit this? · 4m ago")

	// All answered in the terminal, in one line.
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "Q16: Yes. Q17: cctg after all"})
	h.until("closing Q16", hasPrefix("✅ 1.1 · a · answered in terminal: Yes."))
	h.until("closing Q17", hasPrefix("✅ 1.2 · a · answered in terminal: cctg after all"))
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "1.3: go ahead"})
	h.until("closing 1.3", hasPrefix("✅ 1.3 · a · answered in terminal: go ahead"))
}

func TestParseAnswers(t *testing.T) {
	for _, c := range []struct {
		prompt string
		want   []answer
	}{
		{"Q16: yes\nQ17: call it ctg", []answer{{"Q16", "yes"}, {"Q17", "call it ctg"}}},
		{"Q1: Yes. Q2: As you recommend. Q3: No", []answer{{"Q1", "Yes."}, {"Q2", "As you recommend."}, {"Q3", "No"}}},
		{"q1) yes\nand push it\n\nQ2 - no", []answer{{"Q1", "yes and push it"}, {"Q2", "no"}}},
		{"1.3: go ahead", []answer{{"1.3", "go ahead"}}},
		{"Q4:", []answer{{"Q4", ""}}},
		{"I'm not sure about Q3: say more", nil},
		{"Q3 is unclear to me", nil},
		{"how is it going?", nil},
	} {
		if got := parseAnswers(c.prompt); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.prompt, got, c.want)
		}
	}
}

func TestDismissQuestions(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")

	h.turnEnds(twoQuestions)
	p1 := h.expectPrefix(owner, "❓ 1.1 · a · Q16")
	p2 := h.expectPrefix(owner, "❓ 1.2 · a · Q17")
	if p1.Buttons()["✖ Dismiss"] != "dm:1.aaaa1111:1.1" || p2.Buttons()["✖ Dismiss"] != "dm:1.aaaa1111:1.2" {
		t.Fatalf("missing dismiss button on ping: %v", p1.Buttons())
	}

	// Dismiss 1.1 from the ping button.
	h.tg.Tap(owner, p1.MessageID, "dm:1.aaaa1111:1.1")
	if toast := h.tg.Answered(t); toast != "Dismissed 1.1" {
		t.Fatalf("toast %q", toast)
	}
	edited := h.until("dismissed 1.1", func(m fake.Sent) bool {
		return m.MessageID == p1.MessageID && m.Text == "✖ 1.1 · a · dismissed"
	})
	if edited.Keyboard != nil {
		t.Fatalf("dismissed ping should clear buttons: %+v", edited)
	}

	// /pending shows 1.2 and has ✖ Dismiss all.
	h.tg.Send(owner, "/pending")
	pend := h.tg.Next(t)
	if strings.Contains(pend.Text, "1.1") || !strings.Contains(pend.Text, "1.2") || pend.Buttons()["✖ Dismiss all"] != "dma:a" {
		t.Fatalf("pending: %q %v", pend.Text, pend.Buttons())
	}

	// Tap ✖ Dismiss all to clear remaining items; session returns to 💤 idle.
	h.tg.Tap(owner, pend.MessageID, "dma:a")
	h.tg.Answered(t)
	h.until("dismissed 1.2", func(m fake.Sent) bool {
		return m.MessageID == p2.MessageID && m.Text == "✖ 1.2 · a · dismissed"
	})
	h.tg.Send(owner, "/list")
	list := h.until("list idle", func(m fake.Sent) bool {
		return strings.Contains(m.Text, "1 · a · 💤 idle")
	})
	if strings.Contains(list.Text, "❓") {
		t.Fatalf("session should not have ❓ after dismissing all: %s", list.Text)
	}
}
