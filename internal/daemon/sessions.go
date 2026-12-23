package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/drive"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
	"github.com/mehyaa/claude-telegram/internal/transcript"
)

type session struct {
	ID         string     `json:"id"`
	Num        int        `json:"num"`
	PID        int        `json:"pid,omitempty"`
	ProcStart  string     `json:"proc_start,omitempty"` // with PID, tells a reused PID apart
	Cwd        string     `json:"cwd"`
	Branch     string     `json:"branch,omitempty"`
	Name       string     `json:"name,omitempty"`
	Pane       string     `json:"pane,omitempty"`
	TmuxSocket string     `json:"tmux_socket,omitempty"`
	Mailbox    string     `json:"mailbox,omitempty"`
	Transcript string     `json:"transcript,omitempty"`
	ReadTo     int64      `json:"read_to,omitempty"` // how far the transcript has been read
	Version    string     `json:"version,omitempty"`
	Account    string     `json:"account,omitempty"`  // its config folder
	Starting   *starting  `json:"starting,omitempty"` // set until a session ctg started checks in
	Busy       bool       `json:"busy"`
	Ran        bool       `json:"ran,omitempty"`         // a turn has started or ended (Q58)
	TurnFrom   string     `json:"turn_from,omitempty"`   // terminal, telegram, or task
	Tasks      []bgTask   `json:"tasks,omitempty"`       // background work still running (Q82)
	Crons      int        `json:"crons,omitempty"`       // pending scheduled wake-ups
	Wakes      []wake     `json:"wakes,omitempty"`       // what those are
	Artifacts  []artifact `json:"artifacts,omitempty"`   // what it published, the newest first
	IdleAt     time.Time  `json:"idle_at,omitzero"`      // when this idle stretch began
	AskedAt    time.Time  `json:"asked_at,omitzero"`     // when a question was last pinged
	Pinged     bool       `json:"idle_pinged,omitempty"` // the one idle ping was sent or skipped
	RemindAt   int        `json:"remind_at,omitempty"`   // next reminder index; -1 after the last line
	RemindFrom time.Time  `json:"remind_from,omitzero"`  // what that index counts from
	SeenAt     time.Time  `json:"seen_at,omitzero"`      // when the owner last opened it
	Failed     *failed    `json:"failed,omitempty"`      // its last turn ended on an error (failure.go)
	Pings      *bool      `json:"pings,omitempty"`       // nil follows the global setting (Q58)
	Reminders  *bool      `json:"reminders,omitempty"`   // the same, for reminders
	NextItem   int        `json:"next_item"`
	Items      []*item    `json:"items,omitempty"`
	Cards      []*card    `json:"cards,omitempty"` // the messages with its open questions
	Job        string     `json:"job,omitempty"`   // what claude attach takes, when it runs in the background
	Was        []string   `json:"was,omitempty"`   // the IDs it had before a /clear or a move to the background
	Files      []string   `json:"files,omitempty"` // uploads waiting for the next message (Q75)

	tail      *transcript.Tail
	toolUses  map[string]toolUse  // by tool_use_id, from the transcript
	stopIDs   map[string]string   // tool_use_id → task id, for TaskStop
	wokeAt    time.Time           // when a task's end was about to start a turn; zero once one runs
	toolDescs map[string]string   // tool_use_id → its description, for the task it starts
	subs      map[string]*subTail // the subagents' transcripts; only watch uses it
	subsAt    time.Time           // when they were last read
	driving   bool                // keys are being pressed in its pane
	stopAt    time.Time           // when Stop ran, until the turn's lines are read (compat.go)
	heard     bool                // a reply was read since the last such check
	ended     bool                // the same, for the end of a turn
	secrets   []secret            // typed with 🔒 Secret; in memory only, to mask them
}

// bgTask is background work still running. Kind is a key of taskKinds.
type bgTask struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Desc  string    `json:"desc,omitempty"`
	Since time.Time `json:"since,omitzero"`
	Out   string    `json:"out,omitempty"` // where its output goes, when that is known
	Own   bool      `json:"own,omitempty"` // the session's own transcript showed it start; otherwise a subagent started it
}

// secret is text typed with 🔒 Secret. It may show on the screen or in the
// transcript, so what the bot sends masks it for a while (Q27).
type secret struct {
	text  string
	until time.Time
}

// item is something pending for the owner, numbered under its session
// (Q11): 2.1, 2.2, …
type item struct {
	Num        string          `json:"num"`
	Key        string          `json:"key"`
	Kind       string          `json:"kind"`
	Tool       string          `json:"tool,omitempty"`
	Summary    string          `json:"summary"`
	Detail     json.RawMessage `json:"detail,omitempty"`
	Agent      string          `json:"agent,omitempty"` // the subagent that asks, if one does
	Added      time.Time       `json:"added"`
	PingMsg    int64           `json:"ping_msg,omitempty"`    // the ping's Telegram message, to edit when the item closes
	Draft      string          `json:"draft,omitempty"`       // a ❓ block's answer waiting for 📤 Send (Q22)
	AnsweredBy string          `json:"answered_by,omitempty"` // "telegram" once Telegram has sent the answer
	Posted     bool            `json:"posted,omitempty"`      // a question posted in the turn that is still running
	Sent       bool            `json:"sent,omitempty"`        // the answer is typed; Claude Code hasn't taken it yet
	Blocked    string          `json:"blocked,omitempty"`     // why it must be answered in the terminal (Q17)

	sending   bool
	closed    bool
	form      map[string]any // a form's values so far, by field
	waiter    *waiter        // its dialog's hook, which can still take an answer
	decided   bool           // the hook has the answer; Claude Code hasn't acted on it yet
	decidedAt time.Time
	how       string  // what that answer was
	allowed   bool    // it lets a tool run, which can take long
	ignored   bool    // Claude Code didn't act on the answer
	judged    bool    // it has counted for or against the version
	lost      bool    // its hook ended without one
	picks     []pick  // a question's answers collected so far (Q18)
	views     []int64 // messages showing the item with its buttons

	replay     func(*drive.Driver) error // last answer, for 🔁 Retry (Q65)
	replayWhat string
}

// openButton opens the session's menu as a new message, under a ping.
func openButton(s *session) telegram.InlineKeyboardButton {
	return button("Open "+fmt.Sprint(s.Num), "o:"+s.scope())
}

const labelMax = 24

// label is the session's own name, or else its folder and branch, shortened
// for a phone (Q12).
func (s *session) label() string {
	l := s.Name
	if l == "" {
		l = filepath.Base(s.Cwd)
		if s.Branch != "" {
			l += "/" + s.Branch
		}
	}
	return telegram.Clip(l, labelMax)
}

// ref is how messages name a session: "2 myapp-build".
func (s *session) ref() string { return fmt.Sprintf("%d %s", s.Num, s.label()) }

// tag is how message headers name a session: "#2 myapp-build".
// id is the session's ID, or "" for no session.
func (s *session) id() string {
	if s == nil {
		return ""
	}
	return s.ID
}

func (s *session) tag() string {
	if s == nil {
		return ""
	}
	if s.Num > 0 {
		return fmt.Sprintf("#%d %s", s.Num, s.label())
	}
	return s.Name
}

func validCwd(cwd string) bool {
	cwd = strings.TrimSpace(cwd)
	return cwd != "" && filepath.Clean(cwd) != "."
}

// scope is the session's token in button data. The ID prefix keeps a stale
// button from acting on a later session that reused the number.
func (s *session) scope() string { return fmt.Sprintf("%d.%.8s", s.Num, s.ID) }

func (d *Daemon) byID(id string) *session {
	for _, s := range d.st.Sessions {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// byPID finds a live session by its process, for ctg mcp.
func (d *Daemon) byPID(pid int) *session {
	if pid <= 0 {
		return nil
	}
	start, ok := d.cfg.ProcStart(pid)
	for _, s := range d.st.Sessions {
		if s.PID == pid && ok && s.ProcStart == start {
			return s
		}
	}
	return nil
}

func (d *Daemon) byNum(n int) *session {
	for _, s := range d.st.Sessions {
		if s.Num == n {
			return s
		}
	}
	return nil
}

// register adds a session or refreshes one it already knows. A session keeps
// its number for its lifetime; a new one takes the lowest free number (Q11).
func (d *Daemon) register(in ipc.Session, branch string) *session {
	var start string
	if in.PID > 0 {
		start, _ = d.cfg.ProcStart(in.PID)
	}
	s := d.byID(in.ID)
	if s == nil && in.PID > 0 {
		// /clear gives the same process a new session ID; it keeps its number.
		for _, o := range d.st.Sessions {
			if o.PID == in.PID && o.ProcStart == start {
				d.rekey(o, in.ID)
				s = o
				break
			}
		}
	}
	if s == nil && in.Pane != "" {
		for _, o := range d.st.Sessions {
			if o.Starting != nil && o.Pane == in.Pane && o.TmuxSocket == in.TmuxSocket {
				d.rekey(o, in.ID)
				s = o
				break
			}
		}
	}
	if s == nil && in.From != "" {
		s = d.byID(in.From) // its end hasn't been heard of yet
	}
	if s == nil {
		s = d.arrive(in)
	}
	if s != nil && s.ID != in.ID {
		d.rekey(s, in.ID)
	}
	if s == nil {
		s = d.newSession(in.ID)
	}
	if in.Job != "" || s.PID != in.PID || s.ProcStart != start {
		s.Job = in.Job
	}
	s.Starting = nil
	s.PID, s.ProcStart = in.PID, start
	s.Cwd, s.Branch = in.Cwd, branch
	s.Pane, s.TmuxSocket, s.Mailbox = in.Pane, in.TmuxSocket, in.Mailbox
	if s.Transcript != in.Transcript {
		s.tail, s.ReadTo = nil, 0
	}
	s.Transcript, s.Version = in.Transcript, in.Version
	if in.Name != "" {
		s.Name = in.Name
	}
	d.noteAccount(s)
	return s
}

func (d *Daemon) newSession(id string) *session {
	s := &session{ID: id, Num: d.freeNum()}
	if n, ok := d.st.Nums[id]; ok && !d.numTaken(n.Num) {
		s.Num = n.Num // it was resumed
	}
	d.addSession(s)
	return s
}

func (d *Daemon) addSession(s *session) {
	d.st.Sessions = append(d.st.Sessions, s)
	slices.SortFunc(d.st.Sessions, func(a, b *session) int { return a.Num - b.Num })
}

func (d *Daemon) rekey(s *session, id string) {
	if sp, ok := d.st.Mute.Sessions[s.ID]; ok {
		delete(d.st.Mute.Sessions, s.ID)
		d.st.Mute.Sessions[id] = sp
	}
	if d.st.Selected == s.ID {
		d.st.Selected = id
	}
	if f := d.followOf(s.ID); f != nil {
		f.SessionID = id
	}
	if st, ok := d.streams[s.ID]; ok {
		delete(d.streams, s.ID)
		d.streams[id] = st
	}
	s.Was = append(s.Was, s.ID)
	s.ID = id
}

func (d *Daemon) freeNum() int {
	for n := 1; ; n++ {
		if !d.numTaken(n) {
			return n
		}
	}
}

func (d *Daemon) numTaken(n int) bool {
	return d.byNum(n) != nil || slices.ContainsFunc(d.st.Moving, func(m *moving) bool { return m.Session.Num == n })
}

// end forgets a session. Pings for its open items say so.
func (d *Daemon) end(id string) {
	s := d.byID(id)
	if s == nil {
		return
	}
	d.closeItems(s, func(*item) bool { return true })
	if d.followOf(id) != nil {
		d.flushFollowSession(s, true)
		d.removeFollow(id)
		d.reply("⏹ "+s.ref()+" ended; stopped following it.", nil)
	}
	d.drop(s)
	if s.Starting == nil {
		if d.st.Nums == nil {
			d.st.Nums = map[string]numWas{}
		}
		for _, id := range append([]string{id}, s.Was...) {
			d.st.Nums[id] = numWas{s.Num, d.now()}
		}
	}
}

// closeItems closes those of s's items that which picks, because its process
// ended.
func (d *Daemon) closeItems(s *session, which func(*item) bool) {
	var kept []*item
	for _, it := range s.Items {
		if !which(it) {
			kept = append(kept, it)
			continue
		}
		it.closed = true
		it.release(nil)
		text := fmt.Sprintf("⏹ %s · %s · session ended", it.Num, s.label())
		d.finishPing(it, text)
		d.closeOnCards(s, it, text)
	}
	s.Items = kept
}

// drop takes s off the list, with what is kept under its ID.
func (d *Daemon) drop(s *session) {
	id := s.ID
	d.st.Sessions = slices.DeleteFunc(d.st.Sessions, func(o *session) bool { return o == s })
	delete(d.st.Mute.Sessions, id)
	if d.st.Selected == id {
		d.st.Selected = ""
	}
}

// prune ends sessions whose process is gone, or ghost sessions without a
// valid working directory. A SessionEnd hook can be cut off after 1.5 s, so
// the daemon can't rely on hearing about every end.
func (d *Daemon) prune() {
	d.settle()
	var gone []string
	for _, s := range d.st.Sessions {
		if !validCwd(s.Cwd) || (s.PID == 0 && s.Pane == "" && s.Mailbox == "") {
			gone = append(gone, s.ID)
			continue
		}
		if s.PID == 0 {
			continue
		}
		if start, ok := d.cfg.ProcStart(s.PID); !ok || start != s.ProcStart {
			gone = append(gone, s.ID)
		}
	}
	for _, id := range gone {
		d.end(id)
	}
}

// addItem records a pending item and pings, unless a mute covers the
// session or the item is being replayed. Adding a key twice is harmless.
func (d *Daemon) addItem(s *session, in ipc.Item, at time.Time, replay bool) *item {
	for _, it := range s.Items {
		if it.Key == in.Key {
			return it
		}
	}
	if in.Kind == ipc.KindPost {
		return d.post(s, in, at, replay)
	}
	it := d.newItem(s, in, at)
	muted := d.noteMuted(s)
	if !muted && !replay && d.chatID != 0 {
		d.ping(s, it)
	}
	return it
}

// newItem numbers a pending item and records it.
func (d *Daemon) newItem(s *session, in ipc.Item, at time.Time) *item {
	if at.IsZero() {
		at = d.now()
	}
	s.NextItem++
	it := &item{
		Num:     fmt.Sprintf("%d.%d", s.Num, s.NextItem),
		Key:     in.Key,
		Kind:    in.Kind,
		Tool:    in.Tool,
		Summary: oneLine(in.Summary),
		Detail:  in.Detail,
		Agent:   in.Agent,
		Added:   at,
	}
	s.Items = append(s.Items, it)
	return it
}

func (it *item) sourceJSON() string {
	b, _ := json.Marshal(map[string]any{
		"num":     it.Num,
		"key":     it.Key,
		"kind":    it.Kind,
		"tool":    it.Tool,
		"summary": it.Summary,
		"detail":  it.Detail,
	})
	return string(b)
}

func (d *Daemon) ping(s *session, it *item) {
	chat := d.chatID
	text := fmt.Sprintf("%s %s · %s · %s", icon(it.Kind), it.Num, s.label(), it.Summary)
	kb := keyboard(row(
		button("Answer", "a:"+s.scope()+":"+it.Num),
		button("✖ Dismiss", "dm:"+s.scope()+":"+it.Num),
		openButton(s),
	))
	tag, sid := s.tag(), s.ID
	src := d.mask(s, it.sourceJSON())
	clipped := telegram.Clip(text, 300)
	btns := buttonLabels(kb)
	d.send(func(ctx context.Context) {
		m, err := d.tg.SendMessage(ctx, chat, clipped, kb)
		if err != nil {
			d.cfg.Log.Warn("sending a ping", "item", it.Num, "err", err)
			return
		}
		d.recordMessage(audit.MessageEntry{
			Op: "send", MsgID: m.MessageID, Kind: "ping", Session: tag, SID: sid, Item: it.Key,
			Text: clipped, Buttons: btns, Sources: []string{src},
		})
		d.mu.Lock()
		it.PingMsg = m.MessageID
		d.save()
		d.mu.Unlock()
	})
}

// closeItem removes an item. Its ping is edited to say how it ended, and
// loses its buttons (Q18). note is "<verb>" or "<verb>: <detail>", such as
// "answered: Colour → Green"; where it was answered is added to the verb.
func (d *Daemon) closeItem(s *session, key, note string) {
	i := slices.IndexFunc(s.Items, func(it *item) bool { return it.Key == key })
	if i < 0 {
		return
	}
	d.closeAt(s, i, note)
}

func (d *Daemon) closeAt(s *session, i int, note string) {
	it := s.Items[i]
	if it.decided {
		if note == "closed" || note == "interrupted" {
			note = it.how // the turn or the subagent ended before the tool's result was read
		} else {
			d.pathWorks(s, it.Kind)
		}
	}
	verb, detail, _ := strings.Cut(note, ": ")
	if verb == "" {
		verb = "closed"
	}
	where := "in terminal"
	if it.AnsweredBy == "telegram" {
		where = "from Telegram"
	}
	text := fmt.Sprintf("✅ %s · %s · %s %s", it.Num, s.label(), verb, where)
	if detail != "" {
		text += ": " + oneLine(detail)
	}
	d.closeWith(s, i, text)
}

// closeWith removes item i and edits its ping, views and card to text.
func (d *Daemon) closeWith(s *session, i int, text string) {
	it := s.Items[i]
	it.closed = true
	it.release(nil)
	s.Items = slices.Delete(s.Items, i, i+1)
	d.finishPing(it, text)
	d.closeOnCards(s, it, text)
}

// finishPing edits an item's ping, and any message showing the item, to
// text without buttons. It runs through the outbox, so it comes after the
// ping itself even when the item closes at once.
func (d *Daemon) finishPing(it *item, text string) {
	chat := d.chatID
	clipped := telegram.Clip(text, 300)
	src := it.sourceJSON()
	d.send(func(ctx context.Context) {
		d.mu.Lock()
		msgs := append([]int64{it.PingMsg}, it.views...)
		d.mu.Unlock()
		for _, msg := range msgs {
			if msg == 0 || chat == 0 {
				continue
			}
			if err := d.tg.EditMessageText(ctx, chat, msg, clipped, nil); err != nil {
				d.cfg.Log.Warn("editing a ping", "item", it.Num, "err", err)
				continue
			}
			d.recordMessage(audit.MessageEntry{
				Op: "edit", MsgID: msg, Kind: "ping",
				Text: clipped, Sources: []string{src},
			})
		}
	})
}

func icon(kind string) string {
	switch kind {
	case ipc.KindPermission:
		return "🔐"
	case ipc.KindPlan:
		return "📋"
	case ipc.KindForm:
		return "📝"
	default:
		return "❓"
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// procStart returns a process's start time from /proc, so a PID that the
// kernel reused doesn't pass for the session that ended.
func procStart(pid int) (string, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", false
	}
	// The command name (field 2) may hold spaces and parentheses; the fields
	// after its closing parenthesis are fixed. They start at field 3, the
	// state, and field 22 is the start time.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return "", false
	}
	return f[19], true
}

func gitBranch(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "branch", "--show-current").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
