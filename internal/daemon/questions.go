package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/blocks"
	"github.com/mehyaa/claude-telegram/internal/drive"
	"github.com/mehyaa/claude-telegram/internal/ipc"
)

// blockDetail is a question's Detail (Q22), posted or closing.
type blockDetail struct {
	Label          string   `json:"label,omitempty"`
	Title          string   `json:"title,omitempty"`
	Question       string   `json:"question"`
	Options        []string `json:"options,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
}

func parseBlock(it *item) blockDetail {
	var b blockDetail
	json.Unmarshal(it.Detail, &b)
	return b
}

func (b blockDetail) json() json.RawMessage {
	raw, _ := json.Marshal(b)
	return raw
}

// name is what the model calls the question: "Q16 Storage".
func (b blockDetail) name() string { return strings.TrimSpace(b.Label + " " + b.Title) }

func (b blockDetail) summary() string {
	s := b.Question
	if b.Title != "" {
		s = b.Title + ": " + s
	}
	if b.Label != "" {
		s = b.Label + " " + s
	}
	return s
}

// accepted is the answer ✅ Accept puts in.
const accepted = "As you recommended."

func blockKey(b blocks.Block) string {
	if b.Label != "" {
		return "block:" + b.Label
	}
	sum := sha256.Sum256([]byte(b.Question))
	return "block:h:" + hex.EncodeToString(sum[:6])
}

// answerLabel is how an answer names its question in the prompt: "Q16", or
// the item's number for a block without one.
func answerLabel(it *item) string {
	if l := parseBlock(it).Label; l != "" {
		return l
	}
	return it.Num
}

// replySeen turns the ❓ blocks of a turn's last reply into pending items
// (Q22) and brings the new ones on one card. A question asked again keeps
// its item. One that isn't stays open: turns also start and end for reasons
// that have nothing to do with it.
func (d *Daemon) replySeen(s *session, reply string, replay bool) {
	var asked []*item
	news := false
	for _, b := range blocks.Parse(reply) {
		q := blockDetail{Label: b.Label, Title: b.Title, Question: b.Question, Recommendation: b.Recommendation}
		it, isNew := d.noteQuestion(s, blockKey(b), ipc.KindBlock, q, time.Time{})
		news = news || isNew
		if !slices.Contains(asked, it) {
			asked = append(asked, it)
		}
	}
	if news {
		// The others come along, so the turn's questions are together.
		d.announce(s, asked, replay)
	}
	d.refreshStatus(s)
}

// onBlock handles a block's buttons. Called with d.mu held.
func (d *Daemon) onBlock(s *session, it *item, op string, oi int) string {
	switch op {
	case "ba":
		it.Draft = accepted
		it.Blocked = ""
		d.save()
		d.refreshStatus(s)
		return "Accepted " + answerLabel(it)
	case "bo":
		q := parseBlock(it)
		if oi < 1 || oi > len(q.Options) {
			return ""
		}
		it.Draft = q.Options[oi-1]
		d.save()
		d.refreshStatus(s)
		return answerLabel(it) + ": " + it.Draft
	case "br":
		d.askFor(s, it, "block", 0, fmt.Sprintf("✍️ Type your answer to %s. /cancel to stop.", answerLabel(it)))
	}
	return ""
}

// drafts are the session's open questions with an answer ready, in order.
func drafts(s *session) []*item {
	var out []*item
	for _, it := range s.Items {
		if it.Kind == ipc.KindBlock && it.Draft != "" && !it.sending && !it.Sent {
			out = append(out, it)
		}
	}
	return out
}

// refreshStatus brings every message that shows the session's questions up
// to date: their cards, and the answers so far.
func (d *Daemon) refreshStatus(s *session) { d.showStatus(s, false) }

// showStatus is refreshStatus; with fresh, the answers so far come with
// 📤 Send in a new message, below what the owner just typed. The card may be
// far up by then.
func (d *Daemon) showStatus(s *session, fresh bool) {
	d.refreshCards(s)
	var open []*item
	for _, it := range s.Items {
		if it.Kind == ipc.KindBlock && !it.Sent {
			open = append(open, it)
		}
	}
	ready := drafts(s)
	msg := d.status[s.ID]
	if msg != nil && msg.id == 0 {
		msg.dirty = true // brought up to date once its message ID is in
		return
	}
	if len(ready) == 0 {
		if msg != nil {
			// Every question is closed or dismissed: the message loses its Send button.
			delete(d.status, s.ID)
			if len(open) == 0 {
				d.edit(msg.id, view{fmt.Sprintf("📝 %s · all answered", s.ref()), nil})
			} else {
				d.edit(msg.id, view{fmt.Sprintf("📝 %s · no answers ready", s.ref()), nil})
			}
		}
		return
	}
	if msg == nil && !fresh {
		return // the card has 📤 Send
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📝 %s · answers to send", s.ref())
	for _, it := range open {
		a := it.Draft
		if a == "" {
			a = "(none yet)"
		}
		fmt.Fprintf(&b, "\n%s: %s", answerLabel(it), a)
	}
	v := view{b.String(), keyboard(row(button(fmt.Sprintf("📤 Send %s", plural(len(ready), "answer")), "bs:"+s.scope())))}
	if msg != nil && !fresh {
		d.edit(msg.id, v)
		return
	}
	if msg != nil {
		d.edit(msg.id, view{v.text, nil}) // the new message below takes over
	}
	msg = &statusMsg{}
	d.status[s.ID] = msg
	chat, id := d.chatID, s.ID
	d.send(func(ctx context.Context) {
		m, err := d.tg.SendMessage(ctx, chat, v.text, v.kb)
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			if d.status[id] == msg {
				delete(d.status, id)
			}
			d.cfg.Log.Warn("sending the answers so far", "err", err)
			return
		}
		msg.id = m.MessageID
		d.origins.note(audit.MessageEntry{Op: "send", MsgID: msg.id, SID: id})
		if msg.last != "" {
			d.edit(msg.id, view{msg.last, nil})
		} else if s := d.byID(id); s != nil && msg.dirty && d.status[id] == msg {
			d.refreshStatus(s)
		}
	})
}

// statusMsg is the message with the answers collected so far (Q22).
type statusMsg struct {
	id    int64  // 0 while it is being sent
	dirty bool   // it changed while it was being sent
	last  string // what it ends as, when that was known before its ID
}

// sendBlocks types the collected answers into the prompt as one message,
// "Q16: … Q17: …", one answer a line (Q22).
func (d *Daemon) sendBlocks(s *session) string {
	ready := drafts(s)
	if len(ready) == 0 {
		return "No answers to send yet."
	}
	var lines []string
	for _, it := range ready {
		lines = append(lines, answerLabel(it)+": "+it.Draft)
	}
	text := strings.Join(lines, "\n")
	// The status message is taken now: UserPromptSubmit may close the
	// questions before the driver is done (seen in the live probe).
	msg := d.status[s.ID]
	delete(d.status, s.ID)
	finish := func(note string) {
		if msg != nil && msg.id == 0 {
			msg.last = note
		} else if msg != nil {
			d.edit(msg.id, view{note, nil})
		} else if slices.ContainsFunc(ready, func(it *item) bool { return !it.closed && s.cardOf(it.Num) == nil }) {
			d.reply(note, nil) // no card says so
		}
		d.refreshCards(s)
	}
	if ok, why := d.canType(s); !ok {
		if s.Pane == "" && s.Mailbox != "" {
			for _, it := range ready {
				it.AnsweredBy, it.Sent = "telegram", true
			}
			d.mailbox(s, text)
			finish(fmt.Sprintf("📨 %s sent to %s through the mailbox:\n%s", plural(len(ready), "answer"), s.ref(), text))
			return ""
		}
		if msg != nil {
			d.status[s.ID] = msg
		}
		return "Can't type into " + s.ref() + ": " + why
	}
	ref := s.ref()
	ok := d.drive(s, "answers", func(dr *drive.Driver) error { return dr.Type(text) }, func(err error) {
		for _, it := range ready {
			it.sending = false
		}
		if err != nil {
			for _, it := range ready {
				it.AnsweredBy = ""
			}
			d.record("refused", ref, "answers: "+whyNot(err))
			d.say(s, "Didn't send the answers to "+ref+": "+whyNot(err)+".")
			if msg != nil && d.status[s.ID] == nil {
				d.status[s.ID] = msg // it still offers 📤 Send
			}
			d.refreshStatus(s)
			return
		}
		for _, it := range ready {
			it.Sent = true
		}
		finish(fmt.Sprintf("📤 %s sent to %s:\n%s", plural(len(ready), "answer"), ref, text))
	})
	if !ok {
		if msg != nil {
			d.status[s.ID] = msg
		}
		return "Keys are being pressed in " + ref + " already; try again in a moment."
	}
	for _, it := range ready {
		it.sending, it.AnsweredBy = true, "telegram"
	}
	d.refreshCards(s)
	d.notePhone(s.ID, text)
	d.record("type", ref, text)
	return ""
}

var (
	// A line that answers questions starts with one: "Q16: …", "1.2: …".
	answerLineRE = regexp.MustCompile(`(?i)^\s*(Q\d+|\d+\.\d+)(?:\s*[:.)]|\s+[-–—])(?:\s+|$)`)
	// More can follow on that line: "Q1: Yes. Q2: No."
	moreAnswersRE = regexp.MustCompile(`(?i)\s(Q\d+)\s*:(?:\s+|$)`)
)

// answer is what a prompt says to one question.
type answer struct{ name, text string } // name is "Q16", or "1.2"

// parseAnswers finds the answers in a prompt. Lines below one belong to it.
func parseAnswers(prompt string) []answer {
	var out []answer
	add := func(text string) {
		if n := len(out); n > 0 {
			out[n-1].text += " " + text
		}
	}
	for _, line := range strings.Split(prompt, "\n") {
		m := answerLineRE.FindStringSubmatchIndex(line)
		if m == nil {
			add(line)
			continue
		}
		out = append(out, answer{name: strings.ToUpper(line[m[2]:m[3]])})
		rest := line[m[1]:]
		for {
			m := moreAnswersRE.FindStringSubmatchIndex(rest)
			if m == nil {
				break
			}
			add(rest[:m[0]])
			out = append(out, answer{name: strings.ToUpper(rest[m[2]:m[3]])})
			rest = rest[m[1]:]
		}
		add(rest)
	}
	for i := range out {
		out[i].text = oneLine(out[i].text)
	}
	return out
}

// questionsAnswered closes the questions a prompt answers by name, whether
// Send typed it or the owner did (Q22). It names each: "Q16: …".
func (d *Daemon) questionsAnswered(s *session, prompt string) {
	if strings.Contains(prompt, "<task-notification>") {
		return // from a background task, not from the owner
	}
	for _, a := range parseAnswers(prompt) {
		i := slices.IndexFunc(s.Items, func(it *item) bool {
			return isQuestion(it) && (it.Num == a.name || parseBlock(it).Label == a.name)
		})
		if i < 0 {
			continue
		}
		note := "answered"
		if a.text != "" {
			note += ": " + a.text
		}
		d.closeAt(s, i, note)
	}
	d.refreshStatus(s)
}
