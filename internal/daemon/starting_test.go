package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// asking starts a harness where /new and /resume open the stub, which asks
// whether to trust folder, relative to the home folder.
func asking(t *testing.T, folder string) (h *harness, st *stub, rec *recTmux, home string) {
	h = newHarness(t).paired()
	home = filepath.Dir(h.paths.Socket)
	if err := os.MkdirAll(filepath.Join(home, "repo", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec = &recTmux{}
	h.cfgEdit = func(c *Config) {
		c.WatchEvery = 20 * time.Millisecond
		c.Tmux = func(args ...string) ([]byte, error) {
			if args[0] == "-S" { // on a session's own server
				rec.mu.Lock()
				rec.calls = append(rec.calls, args)
				rec.mu.Unlock()
				return nil, nil
			}
			out, err := rec.run(args...)
			if args[0] == "new-session" {
				return fmt.Appendf(nil, "%s %s\n", st.pane.ID, st.pane.Socket), err
			}
			return out, err
		}
	}
	h.start()
	st = h.stub("trust", obj{"title": filepath.Join(home, folder)})
	return h, st, rec, home
}

func (h *harness) list() string {
	h.t.Helper()
	h.tg.Send(owner, "/list")
	return h.tg.Next(h.t).Text
}

func TestTrustAfterNew(t *testing.T) {
	h, st, _, home := asking(t, "repo") // the repository is asked about, not the folder in it
	h.tg.Send(owner, "/new my-app "+home+"/repo/sub -- hi")
	h.expectPrefix(owner, "🆕 Starting claude-my-app in ~/repo/sub.")
	ask := h.tg.Next(t)
	if !strings.HasPrefix(ask.Text, "🔐 1 my-app · Claude Code doesn't trust this folder yet:\n~/repo\n") {
		t.Fatalf("%q", ask.Text)
	}
	if l := h.list(); !strings.Contains(l, "1 · my-app · ⏳ starting") {
		t.Fatalf("%s", l)
	}
	h.tg.Tap(owner, ask.MessageID, ask.Buttons()["🔐 Trust…"])
	sure := h.tg.Next(t)
	if sure.MessageID != ask.MessageID || sure.Text != "🔐 1 my-app · Trust ~/repo for good?" || len(st.keys()) != 0 {
		t.Fatalf("%q, keys %v", sure.Text, st.keys())
	}
	h.tg.Tap(owner, sure.MessageID, sure.Buttons()["✅ Yes, trust it"])
	h.expect("🔐 1 my-app · trusted ~/repo. It is starting.")
	if out := st.outcome(t, 1); out["trust"] != filepath.Join(home, "repo") {
		t.Fatalf("%v", out)
	}

	// It checks in from that pane, and keeps its number.
	h.spawn(101)
	n := h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: home + "/repo/sub", Name: "my-app", Pane: st.pane.ID, TmuxSocket: st.pane.Socket}}).Number
	if l := h.list(); n != 1 || !strings.Contains(l, "1 · my-app · 💤 idle") || strings.Contains(l, "2 ·") {
		t.Fatalf("number %d\n%s", n, l)
	}
	h.advance(time.Minute)
	h.tg.Quiet(t, 200*time.Millisecond)
}

func TestTrustCancelled(t *testing.T) {
	h, st, rec, home := asking(t, "repo")
	h.tg.Send(owner, "/new my-app "+home+"/repo")
	h.expectPrefix(owner, "🆕 Starting")
	ask := h.tg.Next(t)
	h.tg.Tap(owner, ask.MessageID, ask.Buttons()["✖ Cancel"])
	h.expect("✖ 1 my-app · not trusted")
	h.expect("🛑 Closed 1 my-app.")
	rec.mu.Lock()
	last := strings.Join(rec.calls[len(rec.calls)-1], " ")
	rec.mu.Unlock()
	if last != "-S "+st.pane.Socket+" kill-pane -t "+st.pane.ID || len(st.keys()) != 0 {
		t.Fatalf("%s, keys %v", last, st.keys())
	}
	if l := h.list(); !strings.Contains(l, "No sessions") {
		t.Fatalf("%s", l)
	}
}

// Only a session from /new, asking about its own folder, is offered Trust.
// Another that doesn't get on shows its screen.
func TestTrustIsNotOffered(t *testing.T) {
	screenOnly := func(t *testing.T, h *harness) {
		t.Helper()
		h.tg.Quiet(t, 200*time.Millisecond)
		h.advance(startIn)
		m := h.tg.Next(t)
		if !strings.Contains(m.Text, "started yet. This is its screen.") || !strings.Contains(m.Text, "Trust this folder?") || m.Buttons()["⏎"] == "" || m.Buttons()["🔐 Trust…"] != "" {
			t.Fatalf("%q %v", m.Text, m.Buttons())
		}
		h.tg.Quiet(t, 100*time.Millisecond) // once
	}
	t.Run("another folder", func(t *testing.T) {
		h, _, _, home := asking(t, "elsewhere")
		h.tg.Send(owner, "/new my-app "+home+"/repo")
		h.expectPrefix(owner, "🆕 Starting")
		screenOnly(t, h)
	})
	t.Run("resume", func(t *testing.T) {
		h, _, _, home := asking(t, "repo")
		const id = "11111111-1111-4111-8111-111111111111"
		h.past(".claude", home+"/repo", id, "old", "", "x")
		h.tg.Send(owner, "/resume")
		list := h.tg.Next(t)
		h.tg.Tap(owner, list.MessageID, "rr:a:"+id)
		h.expectPrefix(owner, "⏪ Resuming")
		screenOnly(t, h)
	})
	t.Run("checked in", func(t *testing.T) {
		h, st, _, _ := asking(t, "repo")
		h.register("aaaa1111", 101, "/work/a", st.pane.ID)
		h.advance(time.Minute)
		h.tg.Tap(owner, 1, "ty:1.aaaa1111")
		h.tg.Answered(t)
		h.tg.Quiet(t, 200*time.Millisecond)
		if len(st.keys()) != 0 {
			t.Fatalf("keys %v", st.keys())
		}
	})
}

func TestStartThatDies(t *testing.T) {
	h, st, _, home := asking(t, "repo")
	h.tg.Send(owner, "/new my-app "+home+"/repo")
	h.expectPrefix(owner, "🆕 Starting")
	h.tg.Next(t)                                  // the trust question
	if err := st.pane.Keys("Enter"); err != nil { // No, exit
		t.Fatal(err)
	}
	h.until("saying it closed", func(m fake.Sent) bool {
		return strings.HasPrefix(m.Text, "⏹ 1 my-app closed before its session started.") && strings.Contains(m.Text, "No, exit")
	})
}
