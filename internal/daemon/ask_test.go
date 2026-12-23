package daemon

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/hook"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

type obj = map[string]any

// hook runs a hook of session aaaa1111, as Claude Code would.
func (h *harness) hook(event string, in obj) string {
	var out bytes.Buffer
	in["session_id"], in["cwd"] = "aaaa1111", "/work/a"
	b, _ := json.Marshal(in)
	hook.Run(event, bytes.NewReader(b), &out, func(string) string { return "" }, h.paths)
	return out.String()
}

// openHook is a PermissionRequest hook waiting beside its dialog.
type openHook struct {
	t   *testing.T
	out chan string
}

func (h *harness) dialog(tool string, input any, agent string) *openHook {
	h.t.Helper()
	o := &openHook{h.t, make(chan string, 1)}
	waiting := func() (n int) {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		for _, s := range h.d.st.Sessions {
			for _, it := range s.Items {
				if it.waiter != nil {
					n++
				}
			}
		}
		return n
	}
	before := waiting()
	go func() {
		o.out <- h.hook("PermissionRequest", obj{"tool_name": tool, "tool_input": input, "agent_id": agent})
	}()
	for end := time.Now().Add(3 * time.Second); waiting() == before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatal("the hook doesn't wait")
		}
	}
	return o
}

// decision is what the hook printed as its answer; nil when it ended with none.
func (o *openHook) decision() obj {
	o.t.Helper()
	select {
	case out := <-o.out:
		if out == "" {
			return nil
		}
		var r struct {
			HookSpecificOutput struct {
				HookEventName string
				Decision      obj
			}
		}
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.HookSpecificOutput.HookEventName != "PermissionRequest" {
			o.t.Fatalf("hook printed %q (%v)", out, err)
		}
		return r.HookSpecificOutput.Decision
	case <-time.After(3 * time.Second):
		o.t.Fatal("the hook is still waiting")
		return nil
	}
}

func (o *openHook) waits() {
	o.t.Helper()
	select {
	case out := <-o.out:
		o.t.Fatalf("the hook ended: %q", out)
	case <-time.After(150 * time.Millisecond):
	}
}

// open taps Answer on a ping and returns the item's view.
func (h *harness) open(ping fake.Sent) fake.Sent {
	h.t.Helper()
	h.tg.Tap(owner, ping.MessageID, ping.Buttons()["Answer"])
	h.tg.Answered(h.t)
	return h.tg.Next(h.t)
}

func pizza() obj {
	opt := func(labels ...string) (out []obj) {
		for _, l := range labels {
			out = append(out, obj{"label": l, "description": "d"})
		}
		return out
	}
	return obj{"questions": []obj{
		{"question": "Which toppings?", "header": "Toppings", "multiSelect": true, "options": opt("Cheese", "Olives", "Basil")},
		{"question": "Which size?", "header": "Size", "multiSelect": false, "options": opt("Small", "Large")},
		{"question": "Which drink?", "header": "Drink", "multiSelect": false, "options": opt("Water", "Juice")},
	}}
}

func TestAnswerQuestionsFromTelegram(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.hook("PreToolUse", obj{"tool_name": "AskUserQuestion", "tool_input": pizza(), "tool_use_id": "toolu_1"})
	ping := h.expect("❓ 1.1 · a · Which toppings? (+2 more)")
	v := h.open(ping) // quicker than the dialog
	if !strings.Contains(v.Text, "it is still opening") || v.Buttons()["Q1 Cheese"] != "" {
		t.Fatalf("%q %v", v.Text, v.Buttons())
	}
	q := h.dialog("AskUserQuestion", pizza(), "")
	v = h.tg.Next(t) // the hook joined the item PreToolUse added: no second ping
	if !strings.HasPrefix(v.Text, "ctg\n\n<b>❓ 1.1 · a</b>\nQ1 · Toppings: Which toppings? (pick any)") {
		t.Fatalf("%q", v.Text)
	}
	tap := func(label string) {
		t.Helper()
		if v.Buttons()[label] == "" {
			t.Fatalf("no button %q in %v", label, v.Buttons())
		}
		h.tg.Tap(owner, v.MessageID, v.Buttons()[label])
		h.tg.Answered(t)
		v = h.tg.Next(t)
	}
	tap("Q1 Cheese")
	tap("Q1 Basil")
	if _, ok := v.Buttons()["📤 Send"]; ok {
		t.Fatal("Send offered before every question has an answer")
	}
	tap("Q2 Large")
	h.tg.Tap(owner, v.MessageID, v.Buttons()["✍️ Q3 Other…"])
	h.tg.Answered(t)
	h.expect("✍️ Type your own answer for Q3. /cancel to stop.")
	h.tg.Send(owner, "Lemonade, cold")
	v = h.until("with Q3's text", func(m fake.Sent) bool { return strings.Contains(m.Text, "✓ ✍️ Lemonade, cold") })
	q.waits()
	h.tg.Tap(owner, v.MessageID, v.Buttons()["📤 Send"])
	h.tg.Answered(t)
	h.until("saying it was sent", hasPrefix("📤 1.1 · a · sent from Telegram (answered: Which toppings? → Cheese, Basil; Which size? → Large; Which drink? → Lemonade, cold). Waiting for Claude Code."))

	var want obj
	in := pizza()
	in["answers"] = obj{"Which toppings?": "Cheese, Basil", "Which size?": "Large", "Which drink?": "Lemonade, cold"}
	b, _ := json.Marshal(obj{"behavior": "allow", "updatedInput": in})
	json.Unmarshal(b, &want)
	if got := q.decision(); !reflect.DeepEqual(got, want) {
		t.Fatalf("decision %v\nwant     %v", got, want)
	}

	// PostToolUse then closes the item; the ping says Telegram answered.
	h.call(ipc.Request{Op: ipc.OpItemDone, SessionID: "aaaa1111", Key: "toolu_1", Note: "answered: Which size? → Large"})
	h.until("closing the ping", func(m fake.Sent) bool {
		return m.MessageID == ping.MessageID && m.Text == "✅ 1.1 · a · answered from Telegram: Which size? → Large"
	})
}

func TestQuestionWithPreviews(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "")
	q := h.dialog("AskUserQuestion", obj{"questions": []obj{{
		"question": "Which mockup?", "header": "Mockup", "multiSelect": false,
		"options": []obj{{"label": "Alpha", "description": "A", "preview": "alpha"}, {"label": "Beta", "description": "B", "preview": "beta"}},
	}}}, "")
	v := h.open(h.expect("❓ 1.1 · a · Which mockup?"))
	h.tg.Tap(owner, v.MessageID, v.Buttons()["Beta"]) // a lone question is answered by the tap
	h.tg.Answered(t)
	in, _ := q.decision()["updatedInput"].(obj)
	if !reflect.DeepEqual(in["answers"], obj{"Which mockup?": "Beta"}) {
		t.Fatalf("%v", in)
	}
}

func TestPermissionsAndPlansFromTelegram(t *testing.T) {
	bash, plan := obj{"command": "touch x.txt"}, obj{"plan": "# Add a file"}
	for _, tc := range []struct {
		tool, button, asks, text string
		input, want              obj
	}{
		{"Bash", "✅ Allow once", "", "", bash, obj{"behavior": "allow"}},
		{"Bash", "❌ Deny", "", "", bash, obj{"behavior": "deny", "message": "The owner denied this.", "interrupt": true}},
		{"Bash", "💬 Deny with a reason…", "💬 Type the reason", "use y.txt instead", bash, obj{"behavior": "deny", "message": "use y.txt instead"}},
		{"ExitPlanMode", "✅ Approve", "", "", plan, obj{"behavior": "allow", "updatedInput": plan}},
		{"ExitPlanMode", "✍️ Change…", "✍️ Type what Claude should change", "two files", plan, obj{"behavior": "deny", "message": "two files"}},
	} {
		t.Run(tc.tool+" "+tc.button, func(t *testing.T) {
			h := newHarness(t).paired().start()
			h.register("aaaa1111", 101, "/work/a", "") // a session outside tmux, too
			q := h.dialog(tc.tool, tc.input, "")
			v := h.open(h.tg.Next(t))
			h.tg.Tap(owner, v.MessageID, v.Buttons()[tc.button])
			h.tg.Answered(t)
			if tc.asks != "" {
				h.expectPrefix(owner, tc.asks)
				h.tg.Send(owner, tc.text)
			}
			if got := q.decision(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decision %v, want %v", got, tc.want)
			}
			// A second tap does nothing.
			h.until("saying it was sent", hasPrefix("📤 1.1 · a · sent from Telegram"))
			h.tg.Tap(owner, v.MessageID, v.Buttons()[tc.button])
			if toast := h.tg.Answered(t); toast != "Still answering it." {
				t.Fatalf("toast %q", toast)
			}
		})
	}
}

// What the paired chat can answer never lasts beyond the one dialog.
func TestDecisionHoldsNoLastingPermission(t *testing.T) {
	var fields []string
	for i, typ := 0, reflect.TypeOf(ipc.Decision{}); i < typ.NumField(); i++ {
		fields = append(fields, typ.Field(i).Name)
	}
	if want := []string{"Behavior", "UpdatedInput", "Message", "Content", "Interrupt"}; !reflect.DeepEqual(fields, want) {
		t.Fatalf("a decision has %v; ADR 0003 allows no lasting permission in it", fields)
	}
}

// transcripts gives session aaaa1111 a transcript, and returns functions that
// write to it and to a subagent's.
func (h *harness) transcripts() (main func(...obj), agent func(id string, lines ...obj)) {
	h.t.Helper()
	path := filepath.Join(filepath.Dir(h.paths.Socket), "t.jsonl")
	write := func(p string, lines []obj) {
		os.MkdirAll(filepath.Dir(p), 0o700)
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			h.t.Fatal(err)
		}
		defer f.Close()
		for _, l := range lines {
			b, _ := json.Marshal(l)
			f.Write(append(b, '\n'))
		}
		os.Chtimes(p, h.clock(), h.clock())
	}
	write(path, []obj{{"type": "system"}})
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: "/work/a", Transcript: path, Pane: "%1", TmuxSocket: "/x"}})
	h.d.watch()
	return func(l ...obj) { write(path, l) }, func(id string, lines ...obj) {
		for _, l := range lines {
			l["isSidechain"] = true
		}
		write(strings.TrimSuffix(path, ".jsonl")+"/subagents/agent-"+id+".jsonl", lines)
	}
}

func use(id, tool string, input any) obj {
	return obj{"type": "assistant", "message": obj{"content": []obj{{"type": "tool_use", "id": id, "name": tool, "input": input}}}}
}

func result(id string, isErr bool) obj {
	return obj{"type": "user", "message": obj{"content": []obj{{"type": "tool_result", "tool_use_id": id, "is_error": isErr, "content": "x"}}}}
}

// Claude Code leaves the hook running when the terminal answers, so ctg ends it.
func TestTerminalAnswersFirst(t *testing.T) {
	h := newHarness(t).paired().start()
	main, _ := h.transcripts()
	in := obj{"command": "touch x.txt"}
	other := obj{"command": "ls"}
	main(use("t1", "Bash", in), use("t2", "Bash", other))
	q := h.dialog("Bash", in, "")
	ping := h.expect("🔐 1.1 · a · Bash: touch x.txt")

	// Another call of the same tool finishing is not this dialog's end.
	main(result("t2", false))
	h.d.watch()
	q.waits()

	main(result("t1", false))
	h.d.watch()
	if got := q.decision(); got != nil {
		t.Fatalf("decision %v after the terminal answered", got)
	}
	if m := h.tg.Next(t); m.MessageID != ping.MessageID || m.Text != "✅ 1.1 · a · allowed in terminal" {
		t.Fatalf("%q", m.Text)
	}
}

func TestSubagentDialogs(t *testing.T) {
	h := newHarness(t).paired().start()
	main, agent := h.transcripts()
	in := obj{"command": "touch x.txt"}
	launch := func(id string) {
		main(use("launch-"+id, "Agent", obj{"description": id}), obj{"type": "user",
			"toolUseResult": obj{"status": "async_launched", "agentId": id},
			"message":       obj{"content": []obj{{"type": "tool_result", "tool_use_id": "launch-" + id, "content": "x"}}}})
		agent(id, use("tool-"+id, "Bash", in))
	}
	launch("a1")
	launch("a2")
	h.d.watch()

	// Two subagents ask for the same command: two dialogs, two pings.
	q1, q2 := h.dialog("Bash", in, "a1"), h.dialog("Bash", in, "a2")
	h.expect("🔐 1.1 · a · Bash: touch x.txt")
	ping2 := h.expect("🔐 1.2 · a · Bash: touch x.txt")

	// Neither the session's turn nor its own calls close them.
	main(use("m1", "Bash", in), result("m1", false), obj{"type": "system", "subtype": "turn_duration"})
	h.d.watch()
	q1.waits()
	q2.waits()

	v := h.open(ping2)
	h.tg.Tap(owner, v.MessageID, v.Buttons()["✅ Allow once"])
	h.tg.Answered(t)
	if got := q2.decision(); got["behavior"] != "allow" {
		t.Fatalf("%v", got)
	}
	q1.waits()
	h.until("saying it was sent", hasPrefix("📤 1.2 · a · sent"))
	agent("a2", result("tool-a2", false))
	h.advance(5 * time.Second) // subagents' transcripts are read that often
	h.d.watch()
	h.until("closing the second", func(m fake.Sent) bool {
		return m.MessageID == ping2.MessageID && m.Text == "✅ 1.2 · a · allowed from Telegram"
	})
	q1.waits()

	// A subagent that is gone takes its dialog along, and an answered one
	// still says how it was answered.
	launch("a3")
	h.d.watch()
	q3 := h.dialog("Bash", in, "a3")
	ping3 := h.until("the third ping", hasPrefix("🔐 1.3 · a · Bash: touch x.txt"))
	v = h.open(ping3)
	h.tg.Tap(owner, v.MessageID, v.Buttons()["✅ Allow once"])
	h.tg.Answered(t)
	q3.decision()
	h.d.mu.Lock()
	h.d.endTask(h.d.byID("aaaa1111"), "a3", false)
	h.d.mu.Unlock()
	h.until("closing the third", func(m fake.Sent) bool {
		return m.MessageID == ping3.MessageID && m.Text == "✅ 1.3 · a · allowed once from Telegram"
	})
	h.d.mu.Lock()
	h.d.endTask(h.d.byID("aaaa1111"), "a1", false)
	h.d.mu.Unlock()
	if got := q1.decision(); got != nil {
		t.Fatalf("%v", got)
	}
}

func TestLostWaits(t *testing.T) {
	const lost = "⚠️ Answer in the terminal: ctg isn't connected to this dialog"
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")

	// The hook is killed: the item can't be answered here any more.
	c, err := net.Dial("unix", h.paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	json.NewEncoder(c).Encode(ipc.Request{Op: ipc.OpAsk, SessionID: "aaaa1111", Item: &ipc.Item{Key: "k", Kind: ipc.KindPermission, Tool: "Bash", Summary: "Bash: one"}})
	v := h.open(h.expect("🔐 1.1 · a · Bash: one"))
	if v.Buttons()["✅ Allow once"] == "" {
		t.Fatalf("%q %v", v.Text, v.Buttons())
	}
	c.Close()
	if m := h.tg.Next(t); m.MessageID != v.MessageID || !strings.Contains(m.Text, lost) || m.Buttons()["📺 Screen"] == "" || m.Buttons()["✅ Allow once"] != "" {
		t.Fatalf("%q %v", m.Text, m.Buttons())
	}

	// The daemon stops: the hook ends without an answer, at once.
	q := h.dialog("Bash", obj{"command": "two"}, "")
	ping := h.expect("🔐 1.2 · a · Bash: two")
	h.stop()
	if got := q.decision(); got != nil {
		t.Fatalf("%v", got)
	}
	h.start()
	h.advance(time.Minute)
	if v := h.open(ping); !strings.Contains(v.Text, lost) {
		t.Fatalf("%q", v.Text)
	}

	// The session ends, or the item is dismissed: nothing is left to wait for.
	q = h.dialog("Bash", obj{"command": "three"}, "")
	ping = h.expect("🔐 1.3 · a · Bash: three")
	h.tg.Tap(owner, ping.MessageID, ping.Buttons()["✖ Dismiss"])
	if got := q.decision(); got != nil {
		t.Fatalf("%v", got)
	}
	q = h.dialog("Bash", obj{"command": "four"}, "")
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111"})
	if got := q.decision(); got != nil {
		t.Fatalf("%v", got)
	}
}
