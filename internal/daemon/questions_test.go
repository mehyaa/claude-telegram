package daemon

import (
	"encoding/json"
	"fmt"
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

const twoCard = "<b>❓ 1 · a · 2 questions</b>\n\n" +
	"<b>Q16 Storage</b>\nSQLite or Postgres?\n➡️ SQLite: one file.\n\n" +
	"<b>Q17 Name</b>\nwhat should the binary be called?\n➡️ ctg."

// post is ctg mcp posting a question.
func (h *harness) post(key, question string, options ...string) string {
	h.t.Helper()
	detail, _ := json.Marshal(map[string]any{"question": question, "options": options, "recommendation": "yes"})
	return h.call(ipc.Request{Op: ipc.OpItemAdd, PID: 101, Item: &ipc.Item{Key: "post:" + key, Kind: ipc.KindPost, Summary: question, Detail: detail}}).Item
}

func TestQuestionCard(t *testing.T) {
	h := newHarness(t).paired().start()
	// The sent prompt stays on screen a while, so UserPromptSubmit arrives
	// before the driver has seen it go, as in the live probe.
	st := h.stub("slowprompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)

	h.turnEnds(twoQuestions)
	card := h.expect(twoCard)
	b := card.Buttons()
	for label, data := range map[string]string{
		"✅ Q16": "ba:1.aaaa1111:1.1", "✍️ Q16": "br:1.aaaa1111:1.1", "✅ Q17": "ba:1.aaaa1111:1.2",
		"✅ Accept all": "ca:1.aaaa1111:1.1", "✖ Dismiss all": "cd:1.aaaa1111:1.1", "Open 1": "o:1.aaaa1111",
	} {
		if b[label] != data {
			t.Fatalf("%s: %q in %v", label, b[label], b)
		}
	}
	h.tg.Quiet(t, 200*time.Millisecond) // one message, and no idle ping on top

	// Accept shows on the card itself.
	h.tg.Tap(owner, card.MessageID, b["✅ Q16"])
	if toast := h.tg.Answered(t); toast != "Accepted Q16" {
		t.Fatalf("toast %q", toast)
	}
	edited := h.tg.Next(t)
	if edited.MessageID != card.MessageID || !strings.Contains(edited.Text, "✍️ Your answer: As you recommended.") || edited.Buttons()["📤 Send 1 answer"] != "bs:1.aaaa1111" {
		t.Fatalf("after Accept: %+v %v", edited, edited.Buttons())
	}

	// A typed answer brings 📤 Send below it.
	h.tg.Tap(owner, card.MessageID, b["✍️ Q17"])
	h.tg.Answered(t)
	h.expect("✍️ Type your answer to Q17. /cancel to stop.")
	h.tg.Send(owner, "call it ctg,\nshort and plain")
	status := h.until("the answers", hasPrefix("📝 1 a · answers to send\nQ16: As you recommended.\nQ17: call it ctg, short and plain"))

	h.tg.Tap(owner, status.MessageID, status.Buttons()["📤 Send 2 answers"])
	h.tg.Answered(t)
	if out := st.outcome(t, 1); out["prompt"] != "Q16: As you recommended.\nQ17: call it ctg, short and plain" {
		t.Fatalf("typed %v", out)
	}
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "Q16: As you recommended.\nQ17: call it ctg, short and plain"})
	var note, done bool
	for !note || !done {
		m := h.tg.Next(t)
		if m.MessageID == status.MessageID && strings.HasPrefix(m.Text, "📤 2 answers sent to 1 a:") && m.Keyboard == nil {
			note = true
		}
		if m.MessageID == card.MessageID && m.Keyboard == nil && strings.Contains(m.Text, "✅ Q16 Storage · answered from Telegram: As you recommended.") &&
			strings.Contains(m.Text, "✅ Q17 Name · answered from Telegram: call it ctg, short and plain") {
			done = true
		}
	}
}

// 📤 Send can be tapped before the bot knows the ID of the message it is on.
func TestSendBeforeTheStatusIsIn(t *testing.T) {
	h := newHarness(t).paired().start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)
	h.turnEnds(twoQuestions)
	card := h.expect(twoCard)
	h.tg.Tap(owner, card.MessageID, card.Buttons()["✍️ Q17"])
	h.tg.Answered(t)
	h.expectPrefix(owner, "✍️ Type your answer")
	time.Sleep(50 * time.Millisecond)
	h.d.mu.Lock()
	it := h.d.byID("aaaa1111").item("1.2")
	it.Draft = "ctg"
	h.d.mu.Unlock()
	// The card's edit goes through; the status message has to wait.
	h.tg.Fail(fake.Failure{Code: 429, RetryAfter: 1}, fake.Failure{Code: 429, RetryAfter: 1})
	h.d.mu.Lock()
	h.d.showStatus(h.d.byID("aaaa1111"), true)
	h.d.sendBlocks(h.d.byID("aaaa1111"))
	h.d.mu.Unlock()
	if out := st.outcome(t, 1); out["prompt"] != "Q17: ctg" {
		t.Fatalf("typed %v", out)
	}
	time.Sleep(1500 * time.Millisecond)
	status := h.until("the answers", hasPrefix("📝 1 a · answers to send"))
	h.until("the note", func(m fake.Sent) bool {
		return m.MessageID == status.MessageID && strings.HasPrefix(m.Text, "📤 1 answer sent to 1 a:") && m.Keyboard == nil
	})
}

// A card that changes back while an edit is on its way is edited again.
func TestCardChangesBackDuringAnEdit(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.turnEnds(twoQuestions)
	card := h.expect(twoCard)
	time.Sleep(50 * time.Millisecond)
	draft := func(text string) {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		s := h.d.byID("aaaa1111")
		s.item("1.1").Draft = text
		h.d.refreshCards(s)
	}
	h.tg.Fail(fake.Failure{Code: 429, RetryAfter: 1})
	draft("no")
	time.Sleep(200 * time.Millisecond) // that edit now waits out the rate limit
	draft("")
	if m := h.tg.Next(t); m.MessageID != card.MessageID || !strings.Contains(m.Text, "Your answer: no") {
		t.Fatalf("%q", m.Text)
	}
	if m := h.tg.Next(t); m.MessageID != card.MessageID || m.Text != twoCard {
		t.Fatalf("%q", m.Text)
	}
}

func TestAcceptAll(t *testing.T) {
	h := newHarness(t).paired().start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)
	h.turnEnds(twoQuestions + "\n❓ **Q18** - **Port**: which one?\n")
	card := h.expectPrefix(owner, "<b>❓ 1 · a · 3 questions</b>")
	if card.Buttons()["✅ Q18"] != "" {
		t.Fatal("Q18 has no recommendation to accept")
	}
	h.tg.Tap(owner, card.MessageID, card.Buttons()["✅ Accept all"])
	if toast := h.tg.Answered(t); toast != "Accepted 2" {
		t.Fatalf("toast %q", toast)
	}
	card = h.tg.Next(t)
	h.tg.Tap(owner, card.MessageID, card.Buttons()["📤 Send 2 answers"])
	h.tg.Answered(t)
	if out := st.outcome(t, 1); out["prompt"] != "Q16: As you recommended.\nQ17: As you recommended." {
		t.Fatalf("typed %v", out)
	}
	// Until Claude Code takes them they can't be sent twice.
	sent := h.until("sent", func(m fake.Sent) bool { return strings.Contains(m.Text, "📤 Sent, waiting for Claude Code") })
	if sent.MessageID != card.MessageID || sent.Buttons()["✅ Q16"] != "" || sent.Buttons()["✍️ Q18"] == "" {
		t.Fatalf("sent card %v", sent.Buttons())
	}
	h.tg.Quiet(t, 200*time.Millisecond)
	h.tg.Tap(owner, card.MessageID, "bs:1.aaaa1111")
	if toast := h.tg.Answered(t); toast != "No answers to send yet." {
		t.Fatalf("toast %q", toast)
	}
}

func TestPostedQuestionAskedAgain(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "go"})

	// Posted, then repeated in the reply: one item, one message.
	if num := h.post("1", "❓ **Q5** - **Squash**: squash the commits?", "yes", "no"); num != "1.1" {
		t.Fatalf("item %q", num)
	}
	first := h.expect("<b>❓ 1.1 · a · Q5 Squash</b>\nsquash the commits?\n1. yes\n2. no\n➡️ yes")
	h.turnEnds("Done.\n\n❓ **Q5** - **Squash**: shall I squash all of it?\n")
	again := h.tg.Next(t)
	if again.MessageID != first.MessageID || !strings.Contains(again.Text, "shall I squash all of it?\n1. yes\n2. no\n➡️ yes") {
		t.Fatalf("%+v", again)
	}
	h.tg.Quiet(t, 200*time.Millisecond)

	// With a new question beside it, the turn's questions move to one card.
	h.turnEnds("❓ **Q5** - **Squash**: shall I squash all of it?\n\n❓ **Q6** - **Push**: push it?\n➡️ No.")
	moved := h.tg.Next(t)
	if moved.MessageID != first.MessageID || moved.Text != "↓ Asked again below" || moved.Keyboard != nil {
		t.Fatalf("%+v", moved)
	}
	both := h.expectPrefix(owner, "<b>❓ 1 · a · 2 questions</b>\n\n<b>Q5 Squash</b>")
	if both.Buttons()["Q5 no"] != "bo:1.aaaa1111:1.1:2" {
		t.Fatalf("%v", both.Buttons())
	}
	h.tg.Tap(owner, both.MessageID, both.Buttons()["Q5 no"])
	if toast := h.tg.Answered(t); toast != "Q5: no" {
		t.Fatalf("toast %q", toast)
	}
	h.until("the option", func(m fake.Sent) bool { return strings.Contains(m.Text, "✍️ Your answer: no") })

	// Without a number, the words tell.
	h.post("2", "Should I delete the old branch now?")
	h.until("the post", func(m fake.Sent) bool { return strings.HasPrefix(m.Text, "<b>❓ 1.3 · a</b>") })
	h.turnEnds("❓ **Q7** - **Branch**: Should I delete the old branch now?\n➡️ Yes.")
	named := h.tg.Next(t)
	if !strings.HasPrefix(named.Text, "<b>❓ 1.3 · a · Q7 Branch</b>") {
		t.Fatalf("%q", named.Text)
	}

	// A number used again for something else is news.
	h.turnEnds("❓ **Q5** - **Port**: which port does the test server use?\n➡️ 8080.")
	h.until("the new Q5", func(m fake.Sent) bool {
		return m.MessageID > named.MessageID && strings.HasPrefix(m.Text, "<b>❓ 1.1 · a · Q5 Port</b>") && !strings.Contains(m.Text, "Your answer")
	})
}

func TestLongCardsAreSplit(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	var reply strings.Builder
	for i := 1; i <= 11; i++ {
		fmt.Fprintf(&reply, "❓ **Q%d** - **T%d**: %s <&> end%d?\n➡️ Yes.\n\n", i, i, strings.Repeat("word ", 40*i), i)
	}
	fmt.Fprintf(&reply, "❓ **Q12** - **T12**: %s\n➡️ Yes.\n", strings.Repeat("<<<< ", 2000))
	h.turnEnds(reply.String())
	seen := map[string]bool{}
	for len(seen) < 12 {
		m := h.tg.Next(t)
		if n := units(m.Text); n > 4096 {
			t.Fatalf("%d units", n)
		}
		for i := 1; i <= 12; i++ {
			q := fmt.Sprintf("Q%d", i)
			if m.Buttons()["✅ "+q] != "" || strings.Contains(m.Text, " · "+q+" T") {
				if seen[q] {
					t.Fatalf("%s twice", q)
				}
				if seen[q] = true; i < 12 && !strings.Contains(m.Text, fmt.Sprintf("&lt;&amp;&gt; end%d?", i)) {
					t.Fatalf("%s is cut: %s", q, m.Text)
				}
			}
		}
	}
}

func TestCardSurvivesRestart(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.turnEnds(twoQuestions)
	card := h.expect(twoCard)
	h.stop()
	h.start()
	h.tg.Tap(owner, card.MessageID, "dm:1.aaaa1111:1.1")
	h.tg.Answered(t)
	m := h.until("dismissed", func(m fake.Sent) bool { return strings.Contains(m.Text, "✖ Q16 Storage · dismissed") })
	if m.MessageID != card.MessageID || !strings.Contains(m.Text, "what should the binary be called?") {
		t.Fatalf("%+v", m)
	}
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111"})
	m = h.until("ended", func(m fake.Sent) bool { return strings.Contains(m.Text, "⏹ Q17 Name · session ended") })
	if m.MessageID != card.MessageID || m.Keyboard != nil {
		t.Fatalf("%+v", m)
	}
}

// An answer that can't be typed says so on the card, and can be retried.
func TestPostedAnswerRefused(t *testing.T) {
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) { c.DriveWait = 300 * time.Millisecond }
	h.start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)
	h.post("1", "Use SQLite?", "yes", "no")
	card := h.expectPrefix(owner, "<b>❓ 1.1 · a</b>")
	if err := st.pane.Literal("half a thought"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	h.tg.Tap(owner, card.MessageID, card.Buttons()["yes"])
	h.tg.Answered(t)
	m := h.until("refused", func(m fake.Sent) bool { return strings.Contains(m.Text, "⚠️ Not sent: ") })
	if m.MessageID != card.MessageID || m.Buttons()["🔁 Retry"] == "" || !strings.Contains(m.Text, "Use SQLite?") {
		t.Fatalf("%+v %v", m, m.Buttons())
	}
	if err := st.pane.Keys("C-u"); err != nil {
		t.Fatal(err)
	}
	for range "half a thought" {
		st.pane.Keys("BSpace")
	}
	h.tg.Tap(owner, card.MessageID, m.Buttons()["🔁 Retry"])
	h.tg.Answered(t)
	h.until("sent", func(m fake.Sent) bool { return strings.Contains(m.Text, "📤 Sent, waiting for Claude Code: yes") })
	if out := st.outcome(t, 1); out["prompt"] != "[answer to 1.1] yes" {
		t.Fatalf("typed %v", out)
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
	card := h.expect(twoCard)
	h.post("test", "Commit this?")
	h.expectPrefix(owner, "<b>❓ 1.3")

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
	if m := h.tg.Next(t); m.MessageID != card.MessageID || !strings.Contains(m.Text, "ctg or cctg?") {
		t.Fatalf("%+v", m)
	}
	h.tg.Quiet(t, 200*time.Millisecond)
	h.tg.Send(owner, "/pending")
	h.expect("ctg\n\n❓ 1.1 · a · Q16 Storage: SQLite or Postgres? · 4m ago\n❓ 1.2 · a · Q17 Name: ctg or cctg? · 4m ago\n❓ 1.3 · a · Commit this? · 4m ago")

	// All answered in the terminal, in one line.
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "Q16: Yes. Q17: cctg after all"})
	h.until("closing both", func(m fake.Sent) bool {
		return m.MessageID == card.MessageID && strings.Contains(m.Text, "✅ Q16 Storage · answered in terminal: Yes.") &&
			strings.Contains(m.Text, "✅ Q17 Name · answered in terminal: cctg after all")
	})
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
	card := h.expect(twoCard)

	// Dismiss 1.1 from the pending list.
	h.tg.Tap(owner, card.MessageID, "dm:1.aaaa1111:1.1")
	if toast := h.tg.Answered(t); toast != "Dismissed 1.1" {
		t.Fatalf("toast %q", toast)
	}
	edited := h.until("dismissed 1.1", func(m fake.Sent) bool {
		return m.MessageID == card.MessageID && strings.Contains(m.Text, "✖ Q16 Storage · dismissed")
	})
	if b := edited.Buttons(); b["✅ Q16"] != "" || b["✅ Q17"] == "" || b["✖ Dismiss"] != "dm:1.aaaa1111:1.2" {
		t.Fatalf("buttons after dismissing Q16: %v", b)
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
		return m.MessageID == card.MessageID && strings.Contains(m.Text, "✖ Q17 Name · dismissed") && m.Keyboard == nil
	})
	h.tg.Send(owner, "/list")
	list := h.until("list idle", func(m fake.Sent) bool {
		return strings.Contains(m.Text, "1 · a · 💤 idle")
	})
	if strings.Contains(list.Text, "❓") {
		t.Fatalf("session should not have ❓ after dismissing all: %s", list.Text)
	}
}
