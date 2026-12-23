package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
	"github.com/mehyaa/claude-telegram/internal/tmux"
)

// prefs is the global idle-ping settings (Q58). Nil means the default:
// pings on, reminders off.
type prefs struct {
	Pings     *bool `json:"pings,omitempty"`
	Reminders *bool `json:"reminders,omitempty"`
	Host      *bool `json:"host,omitempty"`   // alerts about the machine; on by default
	Blocks    *bool `json:"blocks,omitempty"` // what auto mode blocked; on by default
}

// reminderAfter is how long after going idle each reminder is sent (Q73).
var reminderAfter = []time.Duration{
	5 * time.Minute,
	10 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
	time.Hour,
	2 * time.Hour,
	4 * time.Hour,
	8 * time.Hour,
	12 * time.Hour,
	16 * time.Hour,
}

var reminderLabel = []string{"5m", "10m", "15m", "30m", "1h", "2h", "4h", "8h", "12h", "16h"}

// taskKind is how a kind of background work is shown. reports is set for
// work that comes back to the session when it is done; a shell or a monitor
// may never end.
type taskKind struct {
	id, icon, noun string
	reports        bool
}

var taskKinds = []taskKind{
	{"shell", "🐚", "shell", false},
	{"monitor", "📡", "monitor", false},
	{"agent", "🤖", "agent", true},
	{"workflow", "🕸", "workflow", true},
	{"teammate", "👥", "teammate", true},
	{"cloud", "☁️", "cloud session", true},
	{"mcp", "🔌", "MCP task", true},
	{"task", "🧵", "other task", true},
}

// kindOf is the kind for a type in a Stop hook's background_tasks.
func kindOf(typ string) string {
	switch typ {
	case "shell", "monitor", "workflow", "teammate":
		return typ
	case "subagent", "agent":
		return "agent"
	case "cloud session":
		return "cloud"
	case "MCP task":
		return "mcp"
	default:
		return "task"
	}
}

func (s *session) hasDialog() bool {
	for _, it := range s.Items {
		if isDialog(it) {
			return true
		}
	}
	return false
}

func (s *session) hasWork() bool { return len(s.Tasks) > 0 }

// taskMarks are the icons of the kinds of work running: "🐚🤖".
func (s *session) taskMarks() string {
	marks := ""
	for _, k := range taskKinds {
		if slices.ContainsFunc(s.Tasks, func(t bgTask) bool { return t.Kind == k.id }) {
			marks += k.icon
		}
	}
	return marks
}

func (s *session) taskSummary() string {
	var parts []string
	for _, k := range taskKinds {
		n := 0
		for _, t := range s.Tasks {
			if t.Kind == k.id {
				n++
			}
		}
		if n > 0 {
			parts = append(parts, k.icon+" "+plural(n, k.noun))
		}
	}
	return strings.Join(parts, " · ")
}

// working reports whether background work is running that will come back to
// the session.
func (s *session) working() bool {
	return slices.ContainsFunc(s.Tasks, func(t bgTask) bool {
		i := slices.IndexFunc(taskKinds, func(k taskKind) bool { return k.id == t.Kind })
		return i < 0 || taskKinds[i].reports
	})
}

// settled is the idle that pings: the turn has ended, no dialog is open,
// and no background work will come back. A scheduled wake-up still counts
// (Q82), and so do open questions, which can outlive many turns. With only
// shells and monitors left the ping waits for quietFor.
func (s *session) settled() bool {
	return !s.Busy && !s.hasDialog() && !s.working()
}

// quietFor is how long a session with a shell or a monitor stays quiet
// before it counts as idle: one that ends sooner may start another turn.
const quietFor = 5 * time.Minute

// wokeFor is how long a task's end may take to start a turn. It starts none
// when the notification was for a subagent.
const wokeFor = time.Minute

// waiting is how many questions are open, as a ping puts it.
func (s *session) waiting() string {
	n := 0
	for _, it := range s.Items {
		if isQuestion(it) {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" · ❓ %d waiting", n)
}

// askedJustNow is how long a question's ping stands in for the idle ping:
// a turn that ends by asking doesn't need both.
const askedJustNow = time.Minute

// mark is the short state on a list button (Q57).
func (s *session) mark() string {
	if s.Starting != nil {
		return "⏳"
	}
	if s.hasDialog() {
		return "❓"
	}
	bg := s.taskMarks()
	if s.Busy {
		return "⚙️" + bg
	}
	if s.Failed != nil {
		return "⛔" + bg
	}
	if bg != "" {
		return bg
	}
	if s.Crons > 0 {
		return "💤⏰"
	}
	return "💤"
}

// stateLabel is the state in the list line (Q57).
func (s *session) stateLabel() string {
	m := s.mark()
	switch m {
	case "⏳":
		return "⏳ starting"
	case "❓":
		return "❓ waiting"
	case "💤⏰":
		return "💤⏰"
	case "💤":
		return "💤 idle"
	}
	if strings.HasPrefix(m, "⚙️") {
		return m + " working"
	}
	if strings.HasPrefix(m, "⛔") {
		return m + " stopped"
	}
	for _, k := range taskKinds {
		if m == k.icon {
			return m + " " + k.noun
		}
	}
	return m
}

// titled is how a ping names a session: "2 · myapp-build".
func (s *session) titled() string {
	return fmt.Sprintf("%d · %s", s.Num, s.label())
}

func (d *Daemon) pingsOn(s *session) bool {
	if s != nil && s.Pings != nil {
		return *s.Pings
	}
	if d.st.Prefs.Pings != nil {
		return *d.st.Prefs.Pings
	}
	return true
}

func (d *Daemon) remindersOn(s *session) bool {
	if s != nil && !d.pingsOn(s) {
		return false
	}
	if s != nil && s.Reminders != nil {
		return *s.Reminders
	}
	if d.st.Prefs.Reminders != nil {
		return *d.st.Prefs.Reminders
	}
	return false
}

func turnSource(d *Daemon, s *session, prompt string) string {
	if strings.Contains(prompt, "task-notification") {
		return "task"
	}
	if d.fromPhone(s, prompt) {
		return "telegram"
	}
	return "terminal"
}

// setTasks takes a Stop hook's list of what is running.
func (d *Daemon) setTasks(s *session, tasks []ipc.Task, crons int) {
	old := s.Tasks
	s.Tasks = nil
	for _, t := range tasks {
		if t.ID == "" {
			continue
		}
		bt := bgTask{ID: t.ID, Since: d.now()}
		if i := slices.IndexFunc(old, func(o bgTask) bool { return o.ID == t.ID }); i >= 0 {
			bt = old[i]
		}
		bt.Kind = kindOf(t.Type)
		for _, desc := range []string{t.Description, t.Name, t.Command} {
			if desc != "" {
				bt.Desc = telegram.Clip(oneLine(desc), taskDescMax)
				break
			}
		}
		s.Tasks = append(s.Tasks, bt)
	}
	s.Crons = crons
}

const taskDescMax = 200

// startTask records a task the session's own transcript shows starting.
func (d *Daemon) startTask(s *session, id, kind, desc string) {
	if id == "" {
		return
	}
	i := slices.IndexFunc(s.Tasks, func(t bgTask) bool { return t.ID == id })
	if i < 0 {
		i = len(s.Tasks)
		s.Tasks = append(s.Tasks, bgTask{ID: id, Since: d.now()})
	}
	t := &s.Tasks[i]
	t.Kind, t.Own = kindOf(kind), true
	if desc != "" {
		t.Desc = telegram.Clip(oneLine(desc), taskDescMax)
	}
}

func (s *session) hasTask(id string) bool {
	return id != "" && slices.ContainsFunc(s.Tasks, func(t bgTask) bool { return t.ID == id })
}

// endTask drops a background task. wake is set when a notification for an
// idle session is about to start a turn, so the idle ping waits for that
// turn's Stop (Q82).
func (d *Daemon) endTask(s *session, id string, wake bool) {
	n := slices.DeleteFunc(s.Tasks, func(t bgTask) bool { return t.ID == id })
	if len(n) == len(s.Tasks) {
		return
	}
	s.Tasks = n
	for i := len(s.Items) - 1; i >= 0; i-- {
		if s.Items[i].Agent == id {
			d.closeAt(s, i, "closed") // the subagent that asked is gone
		}
	}
	if wake && !s.Busy {
		s.wokeAt = d.now()
	}
}

// noteIdle starts or clears an idle stretch and sends the one ping (Q58).
// quiet marks the ping as already dealt with, for a replayed hook.
func (d *Daemon) noteIdle(s *session, quiet bool) {
	if s == nil {
		return
	}
	if !s.settled() {
		s.IdleAt = time.Time{}
		s.Pinged = false
		return
	}
	if !s.wokeAt.IsZero() {
		if d.now().Sub(s.wokeAt) < wokeFor {
			return
		}
		s.wokeAt = time.Time{}
	}
	if !s.Ran {
		return
	}
	if s.IdleAt.IsZero() {
		s.IdleAt = d.now()
		s.Pinged = false
	}
	if s.Pinged || quiet || d.chatID == 0 {
		if quiet {
			s.Pinged = true
		}
		return
	}
	skip := s.IdleAt.Sub(s.AskedAt) < askedJustNow
	if s.hasWork() {
		if d.now().Sub(s.IdleAt) < quietFor {
			return
		}
		s.IdleAt = d.now() // reminders count from this ping
	}
	s.Pinged = true
	if skip || !d.pingsOn(s) || d.pingsMuted(s) || d.atTerminal(s) {
		return
	}
	text := "💤 " + s.titled()
	if s.Crons > 0 {
		text = "💤⏰ " + s.titled()
	}
	text += s.waiting()
	if s.hasWork() {
		text += " · " + s.taskSummary() + " still running"
	}
	d.reply(text, keyboard(row(button("Open "+fmt.Sprint(s.Num), "o:"+s.scope()))))
}

// atTerminal is the skip: the turn was typed in the terminal and that tmux
// client was active in the last minute (Q58).
// pingsMuted reports whether mute covers s, including a mute of every session.
func (d *Daemon) pingsMuted(s *session) bool {
	if d.st.Mute.All.on(d.now()) {
		return true
	}
	return s != nil && d.st.Mute.Sessions[s.ID].on(d.now())
}

func (d *Daemon) atTerminal(s *session) bool {
	if s.TurnFrom != "terminal" || s.Pane == "" || d.cfg.ClientActive == nil {
		return false
	}
	return d.cfg.ClientActive(s.TmuxSocket, s.Pane, d.now())
}

// touchSession restarts the reminder clock when a session is opened (Q73).
// The one idle ping is not sent again.
func (d *Daemon) touchSession(s *session) {
	if s != nil {
		s.SeenAt = d.now()
	}
}

// unanswered are the items to remind of. The questions a turn ended with
// don't count while another turn runs: the owner may well have moved on.
func (s *session) unanswered() []*item {
	var out []*item
	for _, it := range s.Items {
		if !it.decided && !it.sending && !it.Sent && (it.Kind != ipc.KindBlock || s.settled()) {
			out = append(out, it)
		}
	}
	return out
}

// remindSince is when what the owner is reminded of began: the idle stretch,
// or the last question of a session that isn't idle. It is zero when there is
// nothing to say.
func (s *session) remindSince() time.Time {
	its := s.unanswered()
	var t time.Time
	if s.settled() {
		if !s.Pinged || s.Crons > 0 && len(its) == 0 {
			return t
		}
		t = s.IdleAt
	} else {
		for _, it := range its {
			if it.Added.After(t) {
				t = it.Added
			}
		}
	}
	if !t.IsZero() && s.SeenAt.After(t) {
		return s.SeenAt
	}
	return t
}

// remind mentions idle sessions and open questions again, once per session
// and step. Steps that passed unseen, under a mute say, are not made up for.
func (d *Daemon) remind() {
	for _, s := range d.st.Sessions {
		from := s.remindSince()
		if from.IsZero() {
			continue
		}
		if !from.Equal(s.RemindFrom) {
			s.RemindFrom, s.RemindAt = from, 0
		}
		if s.RemindAt < 0 || !d.remindersOn(s) || d.pingsMuted(s) {
			continue
		}
		its := s.unanswered()
		mark := "💤"
		if !s.settled() {
			mark = "❓"
		}
		waited := d.now().Sub(from)
		if s.RemindAt >= len(reminderAfter) {
			d.say(s, fmt.Sprintf("%s %s: no more reminders", mark, s.titled()))
			s.RemindAt = -1
			continue
		}
		if waited < reminderAfter[s.RemindAt] {
			continue
		}
		for s.RemindAt+1 < len(reminderAfter) && waited >= reminderAfter[s.RemindAt+1] {
			s.RemindAt++
		}
		text := fmt.Sprintf("%s %s · %s", mark, s.titled(), reminderLabel[s.RemindAt])
		s.RemindAt++
		if len(its) == 0 {
			d.say(s, text)
			continue
		}
		text += fmt.Sprintf(" · %d waiting", len(its))
		for i, it := range its {
			if i == remindItems {
				text += fmt.Sprintf("\n… and %d more", len(its)-i)
				break
			}
			text += fmt.Sprintf("\n%s %s %s", icon(it.Kind), it.Num, telegram.Clip(d.mask(s, it.Summary), 100))
		}
		d.reply(text, keyboard(row(button("❓ Pending", "p:"+s.scope()), button("Open "+fmt.Sprint(s.Num), "o:"+s.scope()))))
	}
}

// remindItems is how many items a reminder names.
const remindItems = 5

func (d *Daemon) settingsView() view {
	pings, rem := "on", "off"
	if !d.pingsOn(nil) {
		pings = "off"
	}
	if d.st.Prefs.Reminders != nil && *d.st.Prefs.Reminders {
		rem = "on"
	}
	alerts := "off"
	if d.hostOn() {
		alerts = "on"
	}
	blocks := "off"
	if d.blocksOn() {
		blocks = "on"
	}
	text := fmt.Sprintf("%s\n\n⚙️ Settings\nIdle pings: %s\nReminders: %s\nHost alerts: %s\nAuto mode blocks: %s\n\nReminders start 5 minutes after a session goes idle or asks something, and stop after 16 hours. Host alerts tell of a full disk, memory running out, and services that fail.", d.header(), pings, rem, alerts, blocks)
	return view{text, keyboard(
		row(button("Idle pings: "+pings, "sg:a:p"), button("Reminders: "+rem, "sg:a:r")),
		row(button("Host alerts: "+alerts, "sg:a:h"), button("Auto mode blocks: "+blocks, "sg:a:b")),
		row(button("👤 Accounts", "ac:a"), button("«", "l")),
	)}
}

func (d *Daemon) togglePref(which string) {
	switch which {
	case "p":
		d.st.Prefs.Pings = toggle(d.st.Prefs.Pings, true)
	case "r":
		d.st.Prefs.Reminders = toggle(d.st.Prefs.Reminders, false)
	case "b":
		d.st.Prefs.Blocks = toggle(d.st.Prefs.Blocks, true)
	case "h":
		d.st.Prefs.Host = toggle(d.st.Prefs.Host, true)
	}
}

func toggle(p *bool, def bool) *bool {
	cur := def
	if p != nil {
		cur = *p
	}
	v := !cur
	return &v
}

func (d *Daemon) pingButton(s *session) telegram.InlineKeyboardButton {
	label := "💤 Pings: default"
	switch {
	case s.Pings == nil && d.pingsOn(nil):
		label = "💤 Pings: on"
	case s.Pings == nil:
		label = "💤 Pings: off"
	case *s.Pings:
		label = "💤 Pings: on · session"
	default:
		label = "💤 Pings: off · session"
	}
	return button(label, "ip:"+s.scope())
}

func (d *Daemon) cyclePings(s *session) { s.Pings = nextSetting(s.Pings, false) }

// nextSetting is what a tap changes a session's setting to: the global
// default, then first, then the other, then the default again.
func nextSetting(p *bool, first bool) *bool {
	switch {
	case p == nil:
		return &first
	case *p == first:
		other := !first
		return &other
	default:
		return nil
	}
}

// reminderButton shows whether the session gets reminders. "off" with pings
// off too: a session without idle pings has no reminders (Q73).
func (d *Daemon) reminderButton(s *session) telegram.InlineKeyboardButton {
	label := "⏰ Reminders: off"
	if d.remindersOn(s) {
		label = "⏰ Reminders: on"
	}
	if s.Reminders != nil {
		label += " · session"
	}
	return button(label, "rm:"+s.scope())
}

func (d *Daemon) cycleReminders(s *session) {
	global := d.st.Prefs.Reminders != nil && *d.st.Prefs.Reminders
	s.Reminders = nextSetting(s.Reminders, !global)
}

func clientRecent(socket, pane string, now time.Time) bool {
	return tmux.ClientRecent(socket, pane, time.Minute, now)
}
