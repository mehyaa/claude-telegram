package daemon

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

const setupSchema = `{"type":"object","properties":{
	"zone":{"type":"string","title":"Zone","minLength":2},
	"port":{"type":"integer","minimum":1,"maximum":65535},
	"tls":{"type":"boolean","default":true},
	"size":{"type":"string","enum":["small","large"]},
	"tags":{"type":"array","items":{"type":"string","enum":["a","b","c"]}}},
	"required":["zone","size"]}`

func formInput(schema string) obj {
	return obj{"mcp_server_name": "acme", "message": "Set up the project", "mode": "form", "requested_schema": json.RawMessage(schema)}
}

// elicit runs the Elicitation hook in the background.
func (h *harness) elicit(in obj) *openHook {
	o := &openHook{h.t, make(chan string, 1)}
	go func() { o.out <- h.hook("Elicitation", in) }()
	return o
}

// action is what the form's hook answered; "" when it left the form to the
// terminal.
func (o *openHook) action() (string, obj) {
	o.t.Helper()
	select {
	case out := <-o.out:
		if out == "" {
			return "", nil
		}
		var r struct {
			HookSpecificOutput struct {
				HookEventName, Action string
				Content               obj
			}
		}
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.HookSpecificOutput.HookEventName != "Elicitation" {
			o.t.Fatalf("hook printed %q (%v)", out, err)
		}
		return r.HookSpecificOutput.Action, r.HookSpecificOutput.Content
	case <-time.After(4 * time.Second):
		o.t.Fatal("the hook is still waiting")
		return "", nil
	}
}

func (h *harness) tapped(m fake.Sent, label string) string {
	h.t.Helper()
	data := m.Buttons()[label]
	if data == "" {
		h.t.Fatalf("no button %q in %v", label, m.Buttons())
	}
	h.tg.Tap(owner, m.MessageID, data)
	return h.tg.Answered(h.t)
}

func TestFormFromTelegram(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	o := h.elicit(formInput(setupSchema))
	v := h.open(h.expectPrefix(owner, "📝 1.1 · a · acme asks: Set up the project"))
	for _, want := range []string{"Zone*: not set\n   at least 2 characters", "port: not set\n   1 to 65535", "tls: ✓ yes", "size*: not set"} {
		if !strings.Contains(v.Text, want) {
			t.Errorf("no %q in\n%s", want, v.Text)
		}
	}
	if toast := h.tapped(v, "📤 Send"); toast != "Zone is required." {
		t.Fatalf("toast %q", toast)
	}

	h.tapped(v, "✍️ port…")
	h.expect("✍️ Type port, 1 to 65535. Send - to leave it empty. /cancel to stop.")
	h.tg.Send(owner, "abc")
	h.expect("⚠️ port: that isn't a number. Type it again, or /cancel.")
	h.tg.Send(owner, "70000")
	h.expect("⚠️ port: it must be 1 to 65535. Type it again, or /cancel.")
	h.tg.Send(owner, "8080")
	v = h.tg.Next(t)
	h.tapped(v, "✍️ Zone…")
	h.expect("✍️ Type Zone, at least 2 characters. /cancel to stop.")
	h.tg.Send(owner, "eu")
	v = h.tg.Next(t)
	for _, b := range []string{"tls: no", "size: large", "tags: c", "tags: a", "tags: b", "✓ tags: b"} {
		h.tapped(v, b)
		v = h.tg.Next(t)
	}
	if !strings.Contains(v.Text, "tags: ✓ a, c") || !strings.Contains(v.Text, "tls: ✓ no") {
		t.Fatalf("%s", v.Text)
	}
	o.waits()
	h.tapped(v, "📤 Send")
	act, got := o.action()
	if want := (obj{"zone": "eu", "port": 8080.0, "tls": false, "size": "large", "tags": []any{"a", "c"}}); act != "accept" || !reflect.DeepEqual(got, want) {
		t.Fatalf("%s %v, want %v", act, got, want)
	}
	h.until("closed", hasPrefix("✅ 1.1 · a · answered from Telegram: Zone → eu; port → 8080"))
}

func TestFormDeclined(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	o := h.elicit(formInput(setupSchema))
	h.tapped(h.open(h.expectPrefix(owner, "📝 1.1")), "🚫 Decline")
	if act, content := o.action(); act != "decline" || content != nil {
		t.Fatalf("%s %v", act, content)
	}
	h.until("closed", hasPrefix("✅ 1.1 · a · declined from Telegram"))
}

func TestFormGoesToTheTerminal(t *testing.T) {
	h := newHarness(t).paired()
	active := make(chan bool, 1)
	active <- false
	h.cfgEdit = func(c *Config) {
		c.ClientActive = func(string, string, time.Time) bool { a := <-active; active <- a; return a }
	}
	h.start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	o := h.elicit(formInput(setupSchema))
	v := h.open(h.expectPrefix(owner, "📝 1.1"))
	o.waits()
	<-active
	active <- true // back at the pane
	if act, _ := o.action(); act != "" {
		t.Fatalf("answered %q", act)
	}
	v = h.until("handed back", func(m fake.Sent) bool {
		return strings.Contains(m.Text, "Answer in the terminal: you were at the terminal")
	})
	if b := v.Buttons(); b["📤 Send"] != "" || b["📺 Screen"] == "" || b["🔁 Retry"] != "" {
		t.Fatalf("%v", b)
	}
	// Another server's form is not this one.
	h.hook("ElicitationResult", obj{"mcp_server_name": "other", "mode": "form", "action": "accept"})
	h.tg.Quiet(t, 100*time.Millisecond)
	h.hook("ElicitationResult", obj{"mcp_server_name": "acme", "mode": "form", "action": "accept"})
	h.until("closed", hasPrefix("✅ 1.1 · a · answered in terminal"))

	// Muted, nobody would hear of it.
	<-active
	active <- false
	h.tg.Send(owner, "/mute 1")
	h.tg.Next(t)
	if act, _ := h.elicit(formInput(setupSchema)).action(); act != "" {
		t.Fatalf("answered %q", act)
	}
}

func TestFormOutsideTmuxWaitsTwoMinutes(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "")
	o := h.elicit(formInput(setupSchema))
	h.expectPrefix(owner, "📝 1.1")
	h.advance(formWait - time.Second)
	o.waits()
	h.advance(2 * time.Second)
	if act, _ := o.action(); act != "" {
		t.Fatalf("answered %q", act)
	}
	// In the background there is no terminal to give it to.
	h.toBackground("aaaa1111", "", 102)
	o = h.elicit(formInput(`{"properties":{"n":{"type":"string"}}}`))
	h.expectPrefix(owner, "📝 1.2")
	h.advance(time.Hour)
	time.Sleep(formPoll + 100*time.Millisecond)
	o.waits()
	h.call(ipc.Request{Op: ipc.OpEnd, SessionID: "aaaa1111"})
	o.action()
}

func TestFormForASecret(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	o := h.elicit(formInput(`{"properties":{"password":{"type":"string"}}}`))
	if act, _ := o.action(); act != "" {
		t.Fatalf("answered %q", act)
	}
	v := h.open(h.expectPrefix(owner, "📝 1.1"))
	if !strings.Contains(v.Text, "Answer in the terminal: it asks for a secret (password)") || strings.Contains(v.Text, "not set") {
		t.Fatalf("%s", v.Text)
	}
}

func TestLinkFromAServer(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	link := func(url string) obj {
		return obj{"mcp_server_name": "acme", "message": "Sign in", "mode": "url", "url": url, "elicitation_id": "e1"}
	}
	o := h.elicit(link("https://example.com/login?a=1&b=2"))
	v := h.open(h.expectPrefix(owner, "📝 1.1 · a · acme asks: Sign in"))
	raw, _ := json.Marshal(v.Keyboard)
	if !strings.Contains(v.Text, "https://example.com/login?a=1&amp;b=2") || !strings.Contains(string(raw), `"text":"🔗 Open","url":"https://example.com/login`) {
		t.Fatalf("%s\n%s", v.Text, raw)
	}
	h.tapped(v, "✅ I opened it")
	if act, content := o.action(); act != "accept" || content != nil {
		t.Fatalf("%s %v", act, content)
	}
	h.until("closed", hasPrefix("✅ 1.1"))

	o = h.elicit(link("http://localhost:8123/cb"))
	v = h.open(h.until("the next form", hasPrefix("📝 1.2")))
	if b := v.Buttons(); !strings.Contains(v.Text, "only opens there") || b["✅ I opened it"] != "" {
		t.Fatalf("%s\n%v", v.Text, b)
	}
	h.tapped(v, "🖥 Open in the terminal")
	if act, _ := o.action(); act != "" {
		t.Fatalf("answered %q", act)
	}
	h.until("handed back", func(m fake.Sent) bool { return strings.Contains(m.Text, "you sent it there") })
	h.hook("ElicitationResult", obj{"mcp_server_name": "acme", "mode": "url", "elicitation_id": "e1", "action": "cancel"})
	h.until("closed", hasPrefix("✅ 1.2 · a · cancelled in terminal"))
}

func TestReplyFillsAOneFieldForm(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	o := h.elicit(formInput(`{"properties":{"branch":{"type":"string"}},"required":["branch"]}`))
	ping := h.expectPrefix(owner, "📝 1.1")
	h.known(ping.MessageID)
	h.tg.Reply(owner, ping.MessageID, "main")
	v := h.tg.Next(t)
	if !strings.Contains(v.Text, "branch*: ✓ main") {
		t.Fatalf("%s", v.Text)
	}
	h.tapped(v, "📤 Send")
	if act, got := o.action(); act != "accept" || got["branch"] != "main" {
		t.Fatalf("%s %v", act, got)
	}
}
