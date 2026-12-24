package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/drive"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// awaiting is a piece of text the owner was asked for: an Other answer, a
// reason for denying, a change to a plan, a reply, or text for the remote
// keyboard. It is saved, so a secret sent after a restart is still handled
// as one (Q27); the text itself never is.
type awaiting struct {
	Session string `json:"session"`       // session ID
	Key     string `json:"key,omitempty"` // item key
	Action  string `json:"action"`        // "other", "reason", "change", "reply", "block", "field", "ktype", "ksecret"
	QI      int    `json:"qi,omitempty"`  // the question, for "other", or the field
	Msg     int64  `json:"msg,omitempty"` // the remote keyboard's message, for "ktype" and "ksecret"
	FP      string `json:"fp,omitempty"`  // the screen it showed (Q17)
	// Until is when the request lapses, so a forgotten one doesn't take a
	// later message (found in the step-6 live probe).
	Until time.Time `json:"until"`
}

// awaitFor is how long a request for text stays open.
const awaitFor = 5 * time.Minute

type askInput struct {
	Questions []struct {
		Question    string `json:"question"`
		Header      string `json:"header"`
		MultiSelect bool   `json:"multiSelect"`
		Options     []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
			Preview     string `json:"preview"`
		} `json:"options"`
	} `json:"questions"`
}

func parseAsk(raw json.RawMessage) askInput {
	var in askInput
	json.Unmarshal(raw, &in)
	return in
}

func detailString(raw json.RawMessage, field string) string {
	var m map[string]any
	json.Unmarshal(raw, &m)
	s, _ := m[field].(string)
	return s
}

// canType reports whether the session has a pane to type into, and if not,
// why. It says nothing about what the pane shows: the driver reads the screen
// first and types only into an empty prompt box.
func (d *Daemon) canType(s *session) (bool, string) {
	switch {
	case s.Pane == "":
		return false, "it isn't running in tmux"
	case s.TmuxSocket == "":
		return false, "its tmux server is unknown"
	}
	return true, ""
}

// whyNotAnswer says why an item can't be answered from Telegram, or "".
func (d *Daemon) whyNotAnswer(s *session, it *item) string {
	if it.Blocked != "" {
		return it.Blocked
	}
	if isQuestion(it) {
		// The answer is typed as a prompt, or goes through the mailbox.
		if ok, why := d.canType(s); !ok && s.Mailbox == "" {
			return why
		}
		return ""
	}
	if it.waiter == nil && !it.decided {
		if it.ignored {
			return "Claude Code didn't act on the answer from Telegram"
		}
		if !it.lost && d.now().Sub(it.Added) < opening {
			return "it is still opening, one moment"
		}
		return "ctg isn't connected to this dialog (its hook ended, or ctg started after it opened)"
	}
	return ""
}

// opening is how long a dialog's hook may take to join the item its
// PreToolUse hook added. The view is brought up to date when it does.
const opening = 10 * time.Second

// pick is the answer to one question of a dialog so far: options by number
// (1-based), and Other text.
type pick struct {
	Options []int
	Other   string
}

// drive runs f against the session's pane in the background, one at a time
// per session. done runs afterwards with d.mu held. Called with d.mu held.
func (d *Daemon) drive(s *session, what string, f func(*drive.Driver) error, done func(error)) bool {
	if s.driving {
		return false
	}
	s.driving = true
	term := d.cfg.Terminal(s.TmuxSocket, s.Pane)
	ref := s.ref()
	go func() {
		dr := &drive.Driver{T: term, Wait: d.cfg.DriveWait, Pressed: func(k string) {
			d.record("keys", ref, what+": "+k)
		}}
		err := f(dr)
		d.mu.Lock()
		defer d.mu.Unlock()
		s.driving = false
		done(err)
		d.save()
	}()
	return true
}

// whyNot turns a driver error into the reason shown to the owner (Q17).
func whyNot(err error) string { return err.Error() }

func (d *Daemon) itemByScope(parts []string) (*session, *item) {
	if len(parts) < 3 {
		return nil, nil
	}
	s, ok := d.scopeArg(parts)
	if !ok || s == nil {
		return nil, nil
	}
	for _, it := range s.Items {
		if it.Num == parts[2] {
			return s, it
		}
	}
	return s, nil
}

func (d *Daemon) itemData(op string, s *session, it *item, extra ...any) string {
	data := op + ":" + s.scope() + ":" + it.Num
	for _, e := range extra {
		data += fmt.Sprintf(":%v", e)
	}
	return data
}

// picksFor returns a question's answers so far, one per question.
func picksFor(it *item, n int) []pick {
	if len(it.picks) != n {
		it.picks = make([]pick, n)
	}
	return it.picks
}

func picked(p pick, k int) bool { return slices.Contains(p.Options, k) }

func complete(it *item) bool {
	qs := parseAsk(it.Detail).Questions
	picks := picksFor(it, len(qs))
	for i := range qs {
		if len(picks[i].Options) == 0 && picks[i].Other == "" {
			return false
		}
	}
	return len(qs) > 0
}

func (d *Daemon) itemView(s *session, it *item) view {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s %s · %s\n", d.header(), icon(it.Kind), it.Num, s.label())
	switch it.Kind {
	case ipc.KindPermission:
		b.WriteString(it.Summary)
		if cmd := detailString(it.Detail, "command"); strings.Contains(cmd, "\n") || len(cmd) > 150 {
			b.WriteString("\n\n" + telegram.Clip(cmd, 1500))
		}
	case ipc.KindPlan:
		b.WriteString(telegram.Clip(detailString(it.Detail, "plan"), 1500))
	case ipc.KindQuestion:
		qs := parseAsk(it.Detail).Questions
		picks := picksFor(it, len(qs))
		for qi, q := range qs {
			if qi > 0 {
				b.WriteString("\n")
			}
			prefix := ""
			if len(qs) > 1 {
				prefix = fmt.Sprintf("Q%d · ", qi+1)
			}
			kind := ""
			if q.MultiSelect {
				kind = " (pick any)"
			}
			fmt.Fprintf(&b, "%s%s: %s%s\n", prefix, q.Header, q.Question, kind)
			for oi, o := range q.Options {
				mark := "  "
				if picked(picks[qi], oi+1) {
					mark = "✓ "
				}
				fmt.Fprintf(&b, "%s%d. %s", mark, oi+1, o.Label)
				if o.Description != "" {
					fmt.Fprintf(&b, ": %s", o.Description)
				}
				b.WriteString("\n")
			}
			if picks[qi].Other != "" {
				fmt.Fprintf(&b, "✓ ✍️ %s\n", picks[qi].Other)
			}
		}
	case ipc.KindForm:
		b.WriteString(d.formText(it))
	case ipc.KindPost, ipc.KindBlock:
		if n := parseBlock(it).name(); n != "" {
			b.WriteString(n + "\n")
		}
	default:
		b.WriteString(it.Summary)
	}
	text := strings.TrimRight(b.String(), "\n")
	text = htmlCard(text)
	if isQuestion(it) {
		text += "\n" + d.mask(s, questionHTML(it, questionMax))
	}
	back := row(button("✖ Dismiss", d.itemData("dm", s, it)), button("« Pending", "p:"+s.scope()))
	if it.sending || it.decided {
		return view{text + "\n\n⏳ Answering from Telegram…", keyboard(back)}
	}
	if why := d.whyNotAnswer(s, it); why != "" {
		var extra []telegram.InlineKeyboardButton
		if it.Blocked != "" && !isForm(it) {
			extra = append(extra, button("🔁 Retry", d.itemData("ir", s, it)))
		}
		if it.Kind == ipc.KindPermission && diffable(it.Tool) {
			extra = append(extra, button("🧾 Diff", "di:"+s.scope()+":"+it.Num))
		}
		if ok, _ := canKeys(s); ok {
			extra = append(extra, button("📺 Screen", "sc:"+s.scope()))
		}
		rows := [][]telegram.InlineKeyboardButton{back}
		if len(extra) > 0 {
			rows = [][]telegram.InlineKeyboardButton{extra, back}
		}
		return view{text + "\n\n⚠️ Answer in the terminal: " + why + ".", keyboard(rows...)}
	}

	var rows [][]telegram.InlineKeyboardButton
	switch it.Kind {
	case ipc.KindPermission:
		rows = append(rows,
			row(button("✅ Allow once", d.itemData("pa", s, it)), button("❌ Deny", d.itemData("pd", s, it))),
			row(button("💬 Deny with a reason…", d.itemData("pr", s, it))))
		if diffable(it.Tool) {
			rows = append(rows, row(button("🧾 Diff", "di:"+s.scope()+":"+it.Num)))
		}
	case ipc.KindPlan:
		rows = append(rows, row(button("✅ Approve", d.itemData("la", s, it)), button("✍️ Change…", d.itemData("lc", s, it))))
	case ipc.KindQuestion:
		qs := parseAsk(it.Detail).Questions
		picks := picksFor(it, len(qs))
		for qi, q := range qs {
			var r []telegram.InlineKeyboardButton
			for oi, o := range q.Options {
				label := o.Label
				if len(qs) > 1 {
					label = fmt.Sprintf("Q%d %s", qi+1, label)
				}
				if picked(picks[qi], oi+1) {
					label = "✓ " + label
				}
				r = append(r, button(telegram.Clip(label, 40), d.itemData("qo", s, it, qi, oi+1)))
				if len(r) == 2 {
					rows, r = append(rows, r), nil
				}
			}
			if len(r) > 0 {
				rows = append(rows, r)
			}
			other := "✍️ Other…"
			if len(qs) > 1 {
				other = fmt.Sprintf("✍️ Q%d Other…", qi+1)
			}
			if picks[qi].Other != "" {
				other = "✓ ✍️ " + telegram.Clip(picks[qi].Other, 24)
			}
			rows = append(rows, row(button(other, d.itemData("qx", s, it, qi))))
		}
		if !immediate(it) && complete(it) {
			rows = append(rows, row(button("📤 Send", d.itemData("qs", s, it))))
		}
	case ipc.KindForm:
		rows = append(rows, d.formButtons(s, it)...)
	case ipc.KindPost, ipc.KindBlock:
		rows = append(rows, d.questionButtons(s, it, false)...)
		if n := len(drafts(s)); n > 0 {
			rows = append(rows, row(button("📤 Send "+plural(n, "answer"), "bs:"+s.scope())))
		}
	}
	rows = append(rows, back)
	return view{text, keyboard(rows...)}
}

// immediate is a lone single-choice question, answered as soon as an
// option is tapped.
func immediate(it *item) bool {
	qs := parseAsk(it.Detail).Questions
	return len(qs) == 1 && !qs[0].MultiSelect
}

// showItem shows an item's view: in message msg, or in a new message when
// msg is 0. The item remembers the message, so closing it updates it too.
func (d *Daemon) showItem(s *session, it *item, msg int64) {
	if s.cardAt(msg) != nil {
		d.refreshCards(s) // the button was on its card
		return
	}
	v := d.itemView(s, it)
	if msg != 0 {
		it.addView(msg)
		d.editMode(msg, v, "HTML")
		return
	}
	chat := d.chatID
	tag, sid := s.tag(), s.ID
	src := d.mask(s, it.sourceJSON())
	btns := buttonLabels(v.kb)
	d.send(func(ctx context.Context) {
		m, err := d.tg.SendMessageMode(ctx, chat, v.text, "HTML", v.kb)
		if err != nil {
			d.cfg.Log.Warn("sending an item", "item", it.Num, "err", err)
			return
		}
		d.recordMessage(audit.MessageEntry{
			Op: "send", MsgID: m.MessageID, Kind: "item", Session: tag, SID: sid, Item: it.Key, Mode: "HTML",
			Text: v.text, Buttons: btns, Sources: []string{src},
		})
		d.mu.Lock()
		it.addView(m.MessageID)
		d.mu.Unlock()
	})
}

func (it *item) addView(msg int64) {
	if !slices.Contains(it.views, msg) {
		it.views = append(it.views, msg)
	}
}

// onItem handles the buttons of an item. Called with d.mu held.
func (d *Daemon) onItem(q *telegram.CallbackQuery, parts []string) string {
	msg := q.Message.MessageID
	s, it := d.itemByScope(parts)
	if it == nil {
		d.edit(msg, d.pendingView(s))
		return "That item is closed."
	}
	op := parts[0]
	switch op {
	case "a":
		d.showItem(s, it, 0)
		return ""
	case "i":
		d.showItem(s, it, msg)
		return ""
	case "dm":
		d.dismissItem(s, it)
		return "Dismissed " + it.Num
	}
	if it.sending || it.decided {
		return "Still answering it."
	}
	if op == "ir" {
		return d.retryItem(s, it, msg)
	}
	if why := d.whyNotAnswer(s, it); why != "" {
		d.showItem(s, it, msg)
		return telegram.Clip("Answer it in the terminal: "+why, 190)
	}
	arg := func(i int) int {
		if len(parts) <= i {
			return -1
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return -1
		}
		return n
	}
	switch op {
	case "fo", "fx", "fe", "fd", "fh":
		if isForm(it) {
			return d.onForm(s, it, op, arg(3), arg(4), msg)
		}
	case "pa":
		d.decide(s, it, "allowed once", ipc.Decision{Behavior: ipc.Allow})
	case "pd":
		// Like No in the terminal, this stops the turn. A reason doesn't:
		// Claude carries on with it.
		d.decide(s, it, "denied", ipc.Decision{Behavior: ipc.Deny, Message: "The owner denied this.", Interrupt: true})
	case "pr":
		d.askFor(s, it, "reason", 0, "💬 Type the reason for denying "+it.Num+". /cancel to stop.")
	case "la":
		// Without its input an approval is ignored. It lands in manual mode.
		d.decide(s, it, "approved", ipc.Decision{Behavior: ipc.Allow, UpdatedInput: it.Detail})
	case "lc":
		d.askFor(s, it, "change", 0, "✍️ Type what Claude should change in the plan for "+it.Num+". /cancel to stop.")
	case "qo":
		qi, oi := arg(3), arg(4)
		qs := parseAsk(it.Detail).Questions
		if qi < 0 || qi >= len(qs) || oi < 1 || oi > len(qs[qi].Options) {
			return ""
		}
		picks := picksFor(it, len(qs))
		p := &picks[qi]
		switch {
		case !qs[qi].MultiSelect:
			p.Options, p.Other = []int{oi}, ""
		case picked(*p, oi):
			p.Options = slices.DeleteFunc(p.Options, func(k int) bool { return k == oi })
		default:
			p.Options = append(p.Options, oi)
			slices.Sort(p.Options)
		}
		if immediate(it) {
			d.sendAnswers(s, it)
			return ""
		}
		d.showItem(s, it, msg)
	case "qx":
		qi := arg(3)
		if qs := parseAsk(it.Detail).Questions; qi < 0 || qi >= len(qs) {
			return ""
		}
		d.askFor(s, it, "other", qi, fmt.Sprintf("✍️ Type your own answer for Q%d. /cancel to stop.", qi+1))
	case "qs":
		if !complete(it) {
			return "Answer every question first."
		}
		d.sendAnswers(s, it)
	case "po":
		p := parseBlock(it)
		if oi := arg(3); oi >= 1 && oi <= len(p.Options) {
			d.reply1(s, it, p.Options[oi-1])
		}
	case "pk":
		p := parseBlock(it)
		d.reply1(s, it, "Go with your recommendation: "+p.Recommendation)
	case "px":
		d.askFor(s, it, "reply", 0, "✍️ Type your answer to "+it.Num+". /cancel to stop.")
	case "ba", "bo", "br":
		toast := d.onBlock(s, it, op, arg(3))
		if op != "br" && slices.Contains(it.views, msg) {
			d.showItem(s, it, msg)
		}
		return toast
	}
	return ""
}

func (d *Daemon) askFor(s *session, it *item, action string, qi int, prompt string) {
	d.st.Await = &awaiting{Session: s.ID, Key: it.Key, Action: action, QI: qi, Until: d.now().Add(awaitFor)}
	d.sendAbout(d.chatID, view{prompt, nil}, "", origin{s.ID, it.Key})
}

// takeText uses a message as the text asked for. Called with d.mu held.
func (d *Daemon) takeText(m *telegram.Message, text string) {
	a := d.st.Await
	d.st.Await = nil
	if a.Action == "ktype" || a.Action == "ksecret" {
		d.keyboardText(a, m, text)
		return
	}
	if a.Action == "lastn" {
		d.takeLastN(a, text)
		return
	}
	switch a.Action {
	case "account":
		d.renameAccount(a.Key, text)
		return
	case "newname":
		d.takeNewName(text)
		return
	case "newdir":
		d.takeNewDir(text)
		return
	case "resumename":
		d.takeResumeName(text)
		return
	case "grep":
		d.startGrep(a.Session, text)
		return
	}
	s := d.byID(a.Session)
	var it *item
	if s != nil {
		for _, i := range s.Items {
			if i.Key == a.Key {
				it = i
			}
		}
	}
	if it == nil {
		d.reply("That item is closed, so the text went nowhere.", nil)
		return
	}
	if why := d.whyNotAnswer(s, it); why != "" {
		d.reply("Answer "+it.Num+" in the terminal: "+why+".", nil)
		return
	}
	d.takeItemText(s, it, a.Action, a.QI, text)
}

// takeItemText answers an item with the owner's own words.
func (d *Daemon) takeItemText(s *session, it *item, action string, qi int, text string) {
	switch action {
	case "field":
		d.takeField(s, it, qi, text)
	case "reason":
		d.decide(s, it, "denied: "+oneLine(text), ipc.Decision{Behavior: ipc.Deny, Message: text})
	case "change":
		d.decide(s, it, "sent back: "+oneLine(text), ipc.Decision{Behavior: ipc.Deny, Message: text})
	case "reply":
		d.reply1(s, it, text)
	case "block":
		it.Draft = oneLine(text)
		d.save()
		d.showStatus(s, true)
	case "other":
		qs := parseAsk(it.Detail).Questions
		picks := picksFor(it, len(qs))
		p := &picks[qi]
		p.Other = oneLine(text)
		if !qs[qi].MultiSelect {
			p.Options = nil
		}
		if immediate(it) {
			d.sendAnswers(s, it)
			return
		}
		d.showItem(s, it, 0)
	}
}

// sendAnswers sends a question dialog's collected answers in one go (Q18).
func (d *Daemon) sendAnswers(s *session, it *item) {
	ask := parseAsk(it.Detail)
	answers := map[string]string{}
	var parts []string
	for qi, p := range picksFor(it, len(ask.Questions)) {
		q := ask.Questions[qi]
		var chosen []string
		for _, k := range p.Options {
			chosen = append(chosen, q.Options[k-1].Label)
		}
		if p.Other != "" {
			chosen = append(chosen, p.Other)
		}
		answers[q.Question] = strings.Join(chosen, ", ")
		parts = append(parts, q.Question+" → "+answers[q.Question])
	}
	d.decide(s, it, "answered: "+strings.Join(parts, "; "), ipc.Decision{Behavior: ipc.Allow, UpdatedInput: answered(it.Detail, answers)})
}

// answer types the answer to a question into the prompt, and reports how it
// went in the item's views. Dialogs go through decide.
func (d *Daemon) answer(s *session, it *item, what string, f func(*drive.Driver) error) {
	ok := d.drive(s, "answer "+it.Num, f, func(err error) {
		it.sending = false
		d.typed(s, err)
		if it.closed && err == nil {
			return // its views already say how it ended
		}
		if err != nil {
			it.AnsweredBy = ""
			it.Blocked = whyNot(err)
			d.record("refused", s.ref(), it.Num+": "+it.Blocked)
			for _, msg := range it.views {
				d.showItem(s, it, msg)
			}
			d.refreshCards(s)
			var me *drive.MismatchError
			if errors.As(err, &me) && me.Sent {
				d.showScreen(s, 0, fmt.Sprintf("⚠️ %s · %s · answer in the terminal: %s.", it.Num, s.label(), it.Blocked))
			}
			return
		}
		it.Sent = isQuestion(it)
		d.refreshCards(s)
		d.editViews(it, fmt.Sprintf("📤 %s · %s · sent from Telegram (%s). Waiting for Claude Code.", it.Num, s.label(), what))
	})
	if !ok {
		d.say(s, "Keys are being pressed in "+s.ref()+" already; try again in a moment.")
		return
	}
	it.sending, it.AnsweredBy, it.Blocked = true, "telegram", ""
	it.replay, it.replayWhat = f, what
	d.record("answer", s.ref(), it.Num+" "+what)
	d.refreshCards(s)
	d.editViews(it, fmt.Sprintf("⏳ %s · %s · answering from Telegram (%s)…", it.Num, s.label(), what))
}

// retryItem types a refused question's last answer again (Q65): the same check,
// and no keys unless the screen matches.
func (d *Daemon) retryItem(s *session, it *item, msg int64) string {
	it.Blocked = ""
	if it.replay == nil {
		d.showItem(s, it, msg)
		return "Try the buttons again."
	}
	d.answer(s, it, it.replayWhat, it.replay)
	return ""
}

func (d *Daemon) editViews(it *item, text string) {
	for _, msg := range it.views {
		d.edit(msg, view{text, nil})
	}
}

func (d *Daemon) dismissItem(s *session, it *item) bool {
	if s == nil || it == nil {
		return false
	}
	i := slices.IndexFunc(s.Items, func(x *item) bool { return x == it || x.Num == it.Num })
	if i < 0 {
		return false
	}
	target := s.Items[i]
	d.closeWith(s, i, fmt.Sprintf("✖ %s · %s · dismissed", target.Num, s.label()))
	d.record("dismiss", s.ref(), target.Num)
	d.refreshStatus(s)
	d.noteIdle(s, false)
	return true
}

func (d *Daemon) dismissAll(s *session) int {
	n := 0
	for _, ses := range d.st.Sessions {
		if s != nil && ses != s {
			continue
		}
		for i := len(ses.Items) - 1; i >= 0; i-- {
			it := ses.Items[i]
			d.closeWith(ses, i, fmt.Sprintf("✖ %s · %s · dismissed", it.Num, ses.label()))
			d.record("dismiss", ses.ref(), it.Num)
			n++
		}
		d.refreshStatus(ses)
		d.noteIdle(ses, false)
	}
	return n
}

func (d *Daemon) cmdDismiss(args []string) {
	if len(args) == 0 {
		s := d.byID(d.st.Selected)
		n := d.dismissAll(s)
		if n == 0 {
			d.reply("Nothing pending to dismiss.", nil)
			return
		}
		d.reply(fmt.Sprintf("✖ Dismissed %s.", plural(n, "item")), nil)
		return
	}
	arg := strings.TrimSpace(args[0])
	if strings.EqualFold(arg, "all") {
		n := d.dismissAll(nil)
		if n == 0 {
			d.reply("Nothing pending to dismiss.", nil)
			return
		}
		d.reply(fmt.Sprintf("✖ Dismissed %s.", plural(n, "item")), nil)
		return
	}
	if strings.Contains(arg, ".") {
		for _, s := range d.st.Sessions {
			for _, it := range s.Items {
				if it.Num == arg {
					d.dismissItem(s, it)
					d.reply("✖ Dismissed "+it.Num+".", nil)
					return
				}
			}
		}
		d.reply("No pending item "+arg+".", nil)
		return
	}
	s, err := d.lookup(arg)
	if err != nil {
		d.reply(err.Error(), nil)
		return
	}
	n := d.dismissAll(s)
	if n == 0 {
		d.say(s, "Nothing pending for "+s.ref()+".")
		return
	}
	d.reply(fmt.Sprintf("✖ Dismissed %s for %s.", plural(n, "item"), s.ref()), nil)
}

// reply1 answers a non-blocking question by typing "[answer to 2.3] …"
// into the prompt (Q21), or through the mailbox for a session not in tmux.
func (d *Daemon) reply1(s *session, it *item, text string) {
	it.Draft = oneLine(text)
	msg := fmt.Sprintf("[answer to %s] %s", it.Num, text)
	if ok, _ := d.canType(s); !ok && s.Mailbox != "" {
		it.AnsweredBy, it.Sent = "telegram", true
		d.mailbox(s, msg)
		d.refreshCards(s)
		d.editViews(it, fmt.Sprintf("📨 %s · %s · answered from Telegram through the mailbox.", it.Num, s.label()))
		return
	}
	d.answer(s, it, "answered: "+text, func(dr *drive.Driver) error { return dr.Type(msg) })
}

// sendText sends plain text to the selected session (Q14).
func (d *Daemon) sendText(text string) {
	s := d.byID(d.st.Selected)
	if s == nil {
		d.reply("Pick a session first: /list, then tap one.", nil)
		return
	}
	d.tell(s, text)
}

// tell sends text to s, with the files that wait for it.
func (d *Daemon) tell(s *session, text string) {
	if ok, why := d.canType(s); !ok {
		if s.Pane == "" && s.Mailbox != "" {
			d.mailbox(s, d.withFiles(s, text))
			return
		}
		d.say(s, "Can't type into "+s.ref()+": "+why+".")
		return
	}
	d.typeInto(s, d.withFiles(s, text), false)
}

// typeInto types text into the session's prompt, after Esc when interrupt
// is set (Q5).
func (d *Daemon) typeInto(s *session, text string, interrupt bool) {
	ref := s.ref()
	action := "type"
	if interrupt {
		action = "interrupt"
	}
	ok := d.drive(s, action, func(dr *drive.Driver) error {
		if interrupt {
			if err := dr.Interrupt(); err != nil {
				return err
			}
		}
		if text == "" {
			return nil
		}
		return dr.Type(text)
	}, func(err error) {
		if text != "" && !interrupt {
			d.typed(s, err)
		}
		if err != nil {
			d.noteProblem("tmux: " + err.Error())
			d.record("refused", ref, action+": "+whyNot(err))
			d.say(s, "Didn't type into "+ref+": "+whyNot(err)+".")
			return
		}
		switch {
		case text == "":
			d.say(s, "⏹ Esc pressed in "+ref+".")
		case interrupt:
			d.say(s, "⏹ Esc, then ⌨️ typed into "+ref+".")
		default:
			d.say(s, "⌨️ Typed into "+ref+".")
		}
	})
	if !ok {
		d.say(s, "Keys are being pressed in "+ref+" already; try again in a moment.")
		return
	}
	if text != "" {
		d.notePhone(s.ID, text)
	}
	d.record(action, ref, text)
}

// mailbox posts text to a session's messaging socket. It arrives as a
// message from another session, with no user authority (Q9).
func (d *Daemon) mailbox(s *session, text string) {
	ref, path := s.ref(), s.Mailbox
	d.record("mailbox", ref, text)
	go func() {
		err := mailboxPost(path, text)
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			d.say(s, "Couldn't reach "+ref+"'s mailbox: "+err.Error())
			return
		}
		d.say(s, "📨 Sent to "+ref+" through the mailbox. It arrives as a message from another session, without your authority.")
	}()
}

func mailboxPost(path, text string) error {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	if err != nil {
		return err
	}
	_, err = c.Write(append(line, '\n'))
	return err
}
