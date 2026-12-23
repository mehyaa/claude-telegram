package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

func (h *harness) fails(id, kind, message string) {
	h.t.Helper()
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: id, State: ipc.StateIdle, Failure: &ipc.Failure{Kind: kind, Message: message}})
}

const limitText = "You've hit your 5-hour limit · resets 2pm (Europe/Istanbul)"

func TestEveryFailureHasATitle(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range []string{
		"rate_limit", "authentication_failed", "oauth_org_not_allowed", "account_on_hold", "billing_error", "invalid_request",
		"model_not_found", "server_error", "max_output_tokens", "cloud_credential_error", "unknown", "brand_new_error",
	} {
		title := failTitle(k)
		if title == "" || seen[title] {
			t.Errorf("%s: %q", k, title)
		}
		seen[title] = true
	}
	if got := failTitle("brand_new_error"); !strings.HasSuffix(got, "brand new error") {
		t.Errorf("an unknown type is %q", got)
	}
}

func TestFailurePing(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.fails("aaaa1111", "server_error", "API Error: Can't reach the API server")
	ping := h.expect("⚠️ The API failed or can't be reached\nCan't reach the API server\n1 · a")
	if ping.Buttons()["Open 1"] != "o:1.aaaa1111" {
		t.Fatalf("%v", ping.Buttons())
	}
	h.tg.Quiet(t, 150*time.Millisecond) // it stands in for the idle ping
	if l := h.list(); !strings.Contains(l, "⛔ stopped") {
		t.Fatalf("list:\n%s", l)
	}
	// Claude Code trying by itself and failing the same way is no news.
	h.fails("aaaa1111", "server_error", "API Error: Connection reset")
	h.tg.Quiet(t, 150*time.Millisecond)
	// The owner trying is.
	h.d.mu.Lock()
	h.d.st.Sessions[0].TurnFrom = "telegram"
	h.d.mu.Unlock()
	h.fails("aaaa1111", "server_error", "API Error: Connection reset")
	h.expect("⚠️ The API failed or can't be reached\nConnection reset\n1 · a")
}

func TestThreeSessionsAtOneLimitPingOnce(t *testing.T) {
	h := newHarness(t).paired().start()
	for i, id := range []string{"aaaa1111", "bbbb2222", "cccc3333"} {
		h.register(id, 101+i, "/work/"+id[:1], "%1")
	}
	h.fails("aaaa1111", "rate_limit", limitText)
	head := "⛔ Usage limit reached\n" + limitText
	ping := h.expect(head + "\n1 · a")
	h.advance(time.Hour)
	for i, want := range []string{"\n1 · a\n2 · b", "\n1 · a\n2 · b\n3 · c"} {
		h.fails([]string{"bbbb2222", "cccc3333"}[i], "rate_limit", limitText)
		if e := h.expect(head + want); e.Method != "editMessageText" || e.MessageID != ping.MessageID {
			t.Fatalf("not an edit: %+v", e)
		}
	}
	// Another limit is another ping.
	h.fails("aaaa1111", "rate_limit", "You've hit your weekly limit")
	if m := h.expect("⛔ Usage limit reached\nYou've hit your weekly limit\n1 · a"); m.Method != "sendMessage" {
		t.Fatalf("%+v", m)
	}
}

// What comes while the first message is still on its way is not lost.
func TestBundleGrowsWhileItIsSent(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.register("bbbb2222", 102, "/work/b", "%2")
	h.tg.Fail(fake.Failure{Code: 429, RetryAfter: 1})
	h.fails("aaaa1111", "rate_limit", limitText)
	h.fails("bbbb2222", "rate_limit", limitText)
	h.until("both", func(m fake.Sent) bool { return strings.HasSuffix(m.Text, "1 · a\n2 · b") })
}

func TestResumingByItselfIsTold(t *testing.T) {
	h := newHarness(t).paired().start()
	_, write := h.transcriptSession(userLine("hi"))
	// What a transcript holds when the bot first looks is history.
	for reading := false; !reading; time.Sleep(10 * time.Millisecond) {
		h.d.mu.Lock()
		reading = h.d.st.Sessions[0].ReadTo > 0
		h.d.mu.Unlock()
	}
	h.fails("aaaa1111", "rate_limit", limitText)
	h.expectPrefix(owner, "⛔ Usage limit reached")
	reply := func(at time.Time, failed bool) obj {
		return obj{"type": "assistant", "timestamp": at.UTC().Format(time.RFC3339Nano), "isApiErrorMessage": failed,
			"message": obj{"role": "assistant", "content": []obj{{"type": "text", "text": "words"}}}}
	}
	write(reply(h.clock().Add(-time.Second), false), reply(h.clock().Add(time.Second), true)) // from before, and the error itself
	h.tg.Quiet(t, 1200*time.Millisecond)
	h.advance(3 * time.Hour)
	write(reply(h.clock(), false))
	h.expectPrefix(owner, "▶️ Working again\n1 · a, after 3h")
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if m := h.d.st.Sessions[0].stateLabel(); m != "⚙️ working" {
		t.Fatalf("it is %q", m)
	}
}

func TestFailuresObeyMutes(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.tg.Send(owner, "/mute 1")
	h.tg.Next(t)
	h.fails("aaaa1111", "billing_error", "Your card was declined")
	h.tg.Quiet(t, 150*time.Millisecond)
}

func (h *harness) blocks(cmd string) {
	h.t.Helper()
	h.hook("PermissionDenied", obj{"tool_name": "Bash", "tool_input": obj{"command": cmd}, "tool_use_id": "t-" + cmd, "reason": "[Irreversible Local Destruction]"})
}

func TestAutoModeBlocks(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.blocks("rm -rf 1")
	first := h.expect("🚧 1 · a · auto mode blocked\n• Bash: rm -rf 1\n   [Irreversible Local Destruction]")
	for _, c := range []string{"2", "3", "4", "5"} {
		h.advance(10 * time.Second)
		h.blocks("rm -rf " + c)
		if e := h.tg.Next(t); e.Method != "editMessageText" || e.MessageID != first.MessageID || !strings.Contains(e.Text, "rm -rf "+c) {
			t.Fatalf("%+v", e)
		}
	}
	h.advance(10 * time.Minute)
	h.blocks("rm -rf 6")
	if m := h.tg.Next(t); m.Method != "sendMessage" || strings.Contains(m.Text, "rm -rf 5") {
		t.Fatalf("%+v", m)
	}
	h.tg.SendAt(owner, "private", "/settings", h.clock())
	menu := h.tg.Next(t)
	h.tg.Tap(owner, menu.MessageID, menu.Buttons()["Auto mode blocks: on"])
	h.tg.Answered(t)
	h.expectPrefix(owner, "ctg")
	h.advance(10 * time.Minute)
	h.blocks("rm -rf 7")
	h.tg.Quiet(t, 150*time.Millisecond)
}

func (h *harness) remindersOn() {
	h.t.Helper()
	on := true
	h.d.mu.Lock()
	h.d.st.Prefs.Reminders = &on
	h.d.mu.Unlock()
}

func TestRemindersOfQuestions(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.remindersOn()
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.post("1", "Use SQLite?")
	h.tg.Next(t)
	h.post("2", "Rename it?")
	h.tg.Next(t)
	perm := h.dialog("Bash", obj{"command": "make test"}, "")
	h.until("the permission", hasPrefix("🔐"))

	h.advance(4 * time.Minute)
	h.d.tick()
	h.tg.Quiet(t, 150*time.Millisecond)
	h.advance(time.Minute)
	h.d.tick()
	r := h.expect("❓ 1 · a · 5m · 3 waiting\n❓ 1.1 Use SQLite?\n❓ 1.2 Rename it?\n🔐 1.3 Bash: make test")
	if r.Buttons()["❓ Pending"] != "p:1.aaaa1111" {
		t.Fatalf("%v", r.Buttons())
	}
	h.d.tick()
	h.tg.Quiet(t, 150*time.Millisecond)

	// Answering all but one leaves one; dismissing that ends it.
	h.tg.SendAt(owner, "private", "/dismiss 1.3", h.clock())
	h.until("dismissing", hasPrefix("✖ Dismissed 1.3"))
	perm.decision()
	h.tg.SendAt(owner, "private", "/dismiss 1.1", h.clock())
	h.until("dismissing", hasPrefix("✖ Dismissed 1.1"))
	h.advance(10 * time.Minute)
	h.d.tick()
	h.until("a reminder", hasPrefix("❓ 1 · a · 15m · 1 waiting\n❓ 1.2 Rename it?")) // 10m passed unseen
	h.tg.SendAt(owner, "private", "/dismiss 1.2", h.clock())
	h.until("dismissing", hasPrefix("✖ Dismissed 1.2"))
	h.advance(24 * time.Hour)
	h.d.tick()
	h.tg.Quiet(t, 150*time.Millisecond)
}

func TestRemindersDoNotComeInABurstAfterAMute(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.remindersOn()
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.expect("💤 1 · a")
	h.tg.Send(owner, "/mute 2h")
	h.tg.Next(t)
	h.advance(3 * time.Hour)
	h.d.tick()
	h.until("a reminder", hasPrefix("💤 1 · a · 2h"))
	h.d.tick()
	h.tg.Quiet(t, 150*time.Millisecond)
}
