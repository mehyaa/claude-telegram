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

func (h *harness) setState(id, state string, tasks *[]ipc.Task, crons *int) {
	h.t.Helper()
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: id, State: state, Tasks: tasks, Crons: crons})
}

func TestIdlePing(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/api", "%1")
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	ping := h.expect("💤 1 · api")
	if ping.Buttons()["Open 1"] != "o:1.aaaa1111" {
		t.Fatalf("buttons %v", ping.Buttons())
	}
	// One ping per idle stretch.
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.tg.Quiet(t, 200*time.Millisecond)
}

func TestBackgroundWorkDelaysThePing(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	shells := []ipc.Task{{ID: "b123", Type: "shell"}, {ID: "ag1", Type: "subagent"}}
	crons := 0
	h.setState("aaaa1111", ipc.StateIdle, &shells, &crons)
	h.tg.Quiet(t, 200*time.Millisecond)

	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	if !strings.Contains(list.Text, "1 · a · 🐚🤖") || list.Buttons()["1 · a 🐚🤖"] != "s:1.aaaa1111" {
		t.Fatalf("list:\n%s\n%v", list.Text, list.Buttons())
	}

	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.tg.Send(owner, "/list")
	if got := h.tg.Next(t).Text; !strings.Contains(got, "⚙️🐚🤖 working") {
		t.Fatalf("during the turn:\n%s", got)
	}

	none := []ipc.Task{}
	h.setState("aaaa1111", ipc.StateIdle, &none, &crons)
	h.expect("💤 1 · a")
}

func TestScheduledWakeCountsAsIdle(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	none := []ipc.Task{}
	crons := 1
	h.setState("aaaa1111", ipc.StateIdle, &none, &crons)
	h.expect("💤⏰ 1 · a")

	h.tg.Send(owner, "/settings")
	menu := h.tg.Next(t)
	h.tg.Tap(owner, menu.MessageID, menu.Buttons()["Reminders: off"])
	h.tg.Answered(t)
	if got := h.tg.Next(t).Text; !strings.Contains(got, "Reminders: on") {
		t.Fatalf("settings:\n%s", got)
	}
	h.advance(time.Hour)
	h.d.tick()
	h.tg.Quiet(t, 200*time.Millisecond)
}

func TestTerminalSkipsTheIdlePing(t *testing.T) {
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) {
		c.ClientActive = func(string, string, time.Time) bool { return true }
	}
	h.start()
	st := h.stub("prompt", nil)
	h.register("aaaa1111", 101, "/work/a", st.pane.ID)
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.tg.Quiet(t, 200*time.Millisecond)

	// A turn started from the phone still pings, even if the terminal is open.
	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Next(t)
	h.tg.Answered(t)
	h.tg.Send(owner, "from the phone")
	h.expectPrefix(owner, "⌨️ Typed into 1 a")
	h.call(ipc.Request{Op: ipc.OpUpdate, SessionID: "aaaa1111", State: ipc.StateBusy, Prompt: "from the phone"})
	none := []ipc.Task{}
	crons := 0
	h.setState("aaaa1111", ipc.StateIdle, &none, &crons)
	h.expect("💤 1 · a")
}

func TestRemindersAndOpening(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.expect("💤 1 · a")

	h.advance(5 * time.Minute)
	h.d.tick()
	h.tg.Quiet(t, 200*time.Millisecond) // reminders are off

	h.tg.Send(owner, "/settings")
	menu := h.tg.Next(t)
	h.tg.Tap(owner, menu.MessageID, "sg:a:r")
	h.tg.Answered(t)
	h.tg.Next(t)
	h.d.tick()
	h.expect("💤 1 · a · 5m")

	h.advance(5 * time.Minute)
	h.d.tick()
	h.expect("💤 1 · a · 10m")

	// Opening the session starts the schedule over. The message is dated on
	// the daemon's clock: wall time is ten minutes behind it.
	h.tg.SendAt(owner, "private", "/list", h.clock())
	list := h.tg.Next(t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Next(t)
	h.tg.Answered(t)
	h.advance(4 * time.Minute)
	h.d.tick()
	h.tg.Quiet(t, 200*time.Millisecond)
	h.advance(time.Minute)
	h.d.tick()
	h.expect("💤 1 · a · 5m")
}

func TestRemindersStopAfter16Hours(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/api", "%1")
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.expect("💤 1 · api")
	h.tg.SendAt(owner, "private", "/settings", h.clock())
	menu := h.tg.Next(t)
	h.tg.Tap(owner, menu.MessageID, "sg:a:r")
	h.tg.Answered(t)
	h.tg.Next(t)

	// The gaps between 5m, 10m, 15m, 30m, 1h, 2h, 4h, 8h, 12h and 16h.
	for _, gap := range []time.Duration{
		5 * time.Minute, 5 * time.Minute, 5 * time.Minute, 15 * time.Minute,
		30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 4 * time.Hour, 4 * time.Hour,
	} {
		h.advance(gap)
		h.d.tick()
		h.tg.Next(t)
	}
	h.d.tick()
	h.expect("💤 1 · api: no more reminders")
	h.d.tick()
	h.tg.Quiet(t, 200*time.Millisecond)
}

func TestSessionCanTurnIdlePingsOff(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	h.tg.Next(t)
	h.tg.Answered(t)
	h.tg.Tap(owner, list.MessageID, "mm:1.aaaa1111")
	more := h.tg.Next(t)
	h.tg.Answered(t)
	if more.Buttons()["💤 Pings: on"] == "" {
		t.Fatalf("session menu %v", more.Buttons())
	}
	h.tg.Tap(owner, list.MessageID, more.Buttons()["💤 Pings: on"])
	h.tg.Answered(t)
	if got := h.tg.Next(t); got.Buttons()["💤 Pings: off · session"] == "" {
		t.Fatalf("after the tap: %v", got.Buttons())
	}
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.tg.Quiet(t, 200*time.Millisecond)
}

func TestMuteSkipsTheIdlePing(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.tg.Send(owner, "/mute")
	h.expectPrefix(owner, "🔕 Muted all sessions")
	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.setState("aaaa1111", ipc.StateIdle, nil, nil)
	h.tg.Quiet(t, 200*time.Millisecond)
}

func TestMonitorStatusAndSummary(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	mons := []ipc.Task{{ID: "m1", Type: "monitor"}}
	crons := 0
	h.setState("aaaa1111", ipc.StateIdle, &mons, &crons)

	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	if !strings.Contains(list.Text, "1 · a · 📡 monitor") || list.Buttons()["1 · a 📡"] != "s:1.aaaa1111" {
		t.Fatalf("monitor only list:\n%s\n%v", list.Text, list.Buttons())
	}

	both := []ipc.Task{{ID: "b1", Type: "shell"}, {ID: "m1", Type: "monitor"}, {ID: "m2", Type: "monitor"}}
	h.setState("aaaa1111", ipc.StateIdle, &both, &crons)
	h.tg.Send(owner, "/list")
	list = h.tg.Next(t)
	if !strings.Contains(list.Text, "1 · a · 🐚📡") || list.Buttons()["1 · a 🐚📡"] != "s:1.aaaa1111" {
		t.Fatalf("shell+monitor list:\n%s\n%v", list.Text, list.Buttons())
	}

	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	sv := h.tg.Next(t)
	h.tg.Answered(t)
	if !strings.Contains(sv.Text, "🐚 1 shell · 📡 2 monitors") {
		t.Fatalf("sessionView missing task summary:\n%s", sv.Text)
	}

	h.setState("aaaa1111", ipc.StateBusy, nil, nil)
	h.tg.Send(owner, "/list")
	if got := h.tg.Next(t).Text; !strings.Contains(got, "⚙️🐚📡 working") {
		t.Fatalf("busy with shell+monitor:\n%s", got)
	}
}

func TestShellsHoldThePingForFiveMinutes(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	crons := 0
	shell := []ipc.Task{{ID: "b1", Type: "shell", Description: "dev server"}}
	turn := func(tasks []ipc.Task) {
		h.setState("aaaa1111", ipc.StateBusy, nil, nil)
		h.setState("aaaa1111", ipc.StateIdle, &tasks, &crons)
	}
	later := func(d time.Duration) {
		h.advance(d)
		h.d.tick()
	}

	turn(shell)
	later(4 * time.Minute)
	h.tg.Quiet(t, 100*time.Millisecond)
	later(time.Minute)
	h.expect("💤 1 · a · 🐚 1 shell still running")
	later(time.Hour)
	h.tg.Quiet(t, 100*time.Millisecond)

	// The shell ends and starts a turn in time: only that turn's end pings.
	turn(shell)
	later(3 * time.Minute)
	turn([]ipc.Task{})
	h.expect("💤 1 · a")

	// An agent will report back, however long it takes. So will the kinds
	// ctg doesn't know.
	for _, typ := range []string{"subagent", "workflow", "teammate", "cloud session", "MCP task", "new_kind"} {
		turn(append(shell[:1:1], ipc.Task{ID: "x1", Type: typ}))
		later(time.Hour)
		h.tg.Quiet(t, 50*time.Millisecond)
	}
	turn([]ipc.Task{})
	h.expect("💤 1 · a")
}

func TestTaskKinds(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	crons := 0
	var tasks []ipc.Task
	for i, typ := range []string{"shell", "monitor", "subagent", "workflow", "teammate", "cloud session", "MCP task", "new_kind"} {
		tasks = append(tasks, ipc.Task{ID: string(rune('a' + i)), Type: typ})
	}
	h.setState("aaaa1111", ipc.StateIdle, &tasks, &crons)
	h.tg.Send(owner, "/list")
	list := h.tg.Next(t)
	if !strings.Contains(list.Text, "1 · a · 🐚📡🤖🕸👥☁️🔌🧵") {
		t.Fatalf("%s", list.Text)
	}
	h.tg.Tap(owner, list.MessageID, "s:1.aaaa1111")
	v := h.tg.Next(t)
	h.tg.Answered(t)
	if !strings.Contains(v.Text, "🐚 1 shell · 📡 1 monitor · 🤖 1 agent · 🕸 1 workflow · 👥 1 teammate · ☁️ 1 cloud session · 🔌 1 MCP task · 🧵 1 other task") {
		t.Fatalf("%s", v.Text)
	}
	for _, k := range taskKinds {
		if !strings.Contains(legendText, k.icon+" "+k.noun+" — ") {
			t.Errorf("the legend lacks %s %s", k.icon, k.noun)
		}
	}
}

func TestTasksFromTranscripts(t *testing.T) {
	h := newHarness(t).paired().start()
	path := filepath.Join(filepath.Dir(h.paths.Socket), "t.jsonl")
	side := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-1.jsonl")
	os.MkdirAll(filepath.Dir(side), 0o700)
	add := func(path, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(line + "\n")
		f.Close()
		h.advance(10 * time.Second)
		h.d.watch()
	}
	tasks := func(want string) {
		t.Helper()
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		var got []string
		for _, b := range h.d.byID("aaaa1111").Tasks {
			got = append(got, b.ID+" "+b.Kind+" "+b.Desc)
		}
		if g := strings.Join(got, ", "); g != want {
			t.Fatalf("tasks %q, want %q", g, want)
		}
	}
	add(path, `{"type":"system","subtype":"turn_duration"}`)
	h.spawn(101)
	h.call(ipc.Request{Op: ipc.OpRegister, Session: &ipc.Session{ID: "aaaa1111", PID: 101, Cwd: "/work/a", Pane: "%1", TmuxSocket: h.tmuxSocket, Transcript: path, Version: "2.1.356"}})
	h.d.watch()

	add(path, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Monitor","input":{"command":"x","description":"CI runs"}}]}}`)
	add(path, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1"}]},"toolUseResult":{"taskId":"m1","timeoutMs":1,"persistent":true}}`)
	tasks("m1 monitor CI runs")
	add(path, `{"type":"queue-operation","operation":"enqueue","content":"<task-notification>\n<task-id>m1</task-id>\n<summary>Monitor event</summary>\n<event>ok</event>\n</task-notification>"}`)
	tasks("m1 monitor CI runs")

	// The Stop hook names a shell that a subagent started. Its end is only
	// in the subagent's transcript.
	add(side, `{"isSidechain":true,"type":"user","message":{"content":"go"}}`)
	crons := 0
	h.setState("aaaa1111", ipc.StateIdle, &[]ipc.Task{{ID: "m1", Type: "monitor"}, {ID: "s1", Type: "shell", Command: "make test"}}, &crons)
	tasks("m1 monitor CI runs, s1 shell make test")
	add(side, `{"isSidechain":true,"type":"user","message":{"content":"<task-notification>\n<task-id>s1</task-id>\n<status>completed</status>\n<summary>done</summary>\n</task-notification>"}}`)
	tasks("m1 monitor CI runs")
	add(path, `{"type":"queue-operation","operation":"enqueue","content":"<task-notification>\n<task-id>m1</task-id>\n<status>completed</status>\n<summary>Monitor ended</summary>\n</task-notification>"}`)
	tasks("")

	// That was to start a turn. When none comes, the session is idle.
	h.tg.Quiet(t, 100*time.Millisecond)
	h.advance(time.Minute)
	h.d.tick()
	h.expect("💤 1 · a")
}

func TestSessionReminders(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.register("bbbb2222", 102, "/work/b", "%2")
	menu := func() fake.Sent {
		h.t.Helper()
		h.tg.Tap(owner, 1, "mm:1.aaaa1111")
		h.tg.Answered(t)
		return h.tg.Next(t)
	}
	tap := func(label, want string) {
		h.t.Helper()
		m := menu()
		if m.Buttons()[label] == "" {
			t.Fatalf("no %s in %v", label, m.Buttons())
		}
		h.tg.Tap(owner, 1, m.Buttons()[label])
		h.tg.Answered(t)
		if got := h.tg.Next(t); got.Buttons()[want] == "" {
			t.Fatalf("after %s: %v", label, got.Buttons())
		}
	}
	idle := func() {
		h.t.Helper()
		for _, id := range []string{"aaaa1111", "bbbb2222"} {
			h.setState(id, ipc.StateBusy, nil, nil)
			h.setState(id, ipc.StateIdle, nil, nil)
			h.expectPrefix(owner, "💤 ")
		}
		h.advance(5 * time.Minute)
		h.d.tick()
	}

	// Off for every session, on for this one.
	tap("⏰ Reminders: off", "⏰ Reminders: on · session")
	idle()
	h.expect("💤 1 · a · 5m")
	h.tg.Quiet(t, 100*time.Millisecond)

	// On for every session, off for this one.
	h.tg.Tap(owner, 1, "sg:a:r")
	h.tg.Answered(t)
	h.expectPrefix(owner, "ctg")
	tap("⏰ Reminders: on · session", "⏰ Reminders: on")
	tap("⏰ Reminders: on", "⏰ Reminders: off · session")
	idle()
	h.expect("💤 2 · b · 5m")
	h.tg.Quiet(t, 100*time.Millisecond)
}
