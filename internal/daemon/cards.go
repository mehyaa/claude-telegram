package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/blocks"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// A card is the message that brings questions to the phone: those a turn
// ends with, or one the model posted. It is edited as they are answered, so
// it always shows what is still open. Dialogs have a one-line ping instead.
type card struct {
	Msg int64   `json:"msg,omitempty"` // 0 until it is sent
	Qs  []cardQ `json:"qs"`

	moved  bool   // its questions are on a newer card
	queued bool   // an edit is in the outbox
	shown  string // what the message shows, to skip edits that change nothing
}

// cardQ is a question on a card. Done and Short say how it ended, on a card
// of its own and among others.
type cardQ struct {
	Num   string `json:"num"`
	Done  string `json:"done,omitempty"`
	Short string `json:"short,omitempty"`
}

const (
	questionMax   = 3000 // a longer question is cut
	cardQuestions = 8    // the most on one card
	cardUnits     = 3600 // a card is filled up to here, which leaves room for the answers
)

// isQuestion reports whether an item is a posted or a closing question. It
// stays open until it is answered or dismissed, or its session ends.
func isQuestion(it *item) bool {
	return it.Kind == ipc.KindPost || it.Kind == ipc.KindBlock
}

// words are the distinct words of a question, for telling a rewording from
// another question.
func words(s string) map[string]bool {
	w := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		w[f] = true
	}
	return w
}

// overlap is the share of the shorter question's words that the other has.
func overlap(a, b string) float64 {
	wa, wb := words(a), words(b)
	if len(wa) > len(wb) {
		wa, wb = wb, wa
	}
	if len(wa) == 0 {
		return 0
	}
	n := 0
	for w := range wa {
		if wb[w] {
			n++
		}
	}
	return float64(n) / float64(len(wa))
}

// reworded reports whether two questions with the same number are one
// question, and not a number used again for something else.
func reworded(a, b blockDetail) bool {
	return a.Title != "" && strings.EqualFold(a.Title, b.Title) || overlap(a.Title+" "+a.Question, b.Title+" "+b.Question) >= 0.5
}

// findQuestion is the open question q asks again: the one with its number,
// or, when either has no number, with nearly the same words.
func findQuestion(s *session, q blockDetail) *item {
	for _, it := range s.Items {
		if isQuestion(it) && q.Label != "" && parseBlock(it).Label == q.Label {
			return it
		}
	}
	for _, it := range s.Items {
		if !isQuestion(it) {
			continue
		}
		if o := parseBlock(it); (q.Label == "" || o.Label == "") && overlap(o.Question, q.Question) >= 0.8 {
			return it
		}
	}
	return nil
}

// noteQuestion records a question. One that is open already is updated instead,
// however it was asked first, and news says whether the owner should hear of
// it again: only when its number now stands for another question.
func (d *Daemon) noteQuestion(s *session, key, kind string, q blockDetail, at time.Time) (it *item, news bool) {
	it = findQuestion(s, q)
	if it == nil {
		it = d.newItem(s, ipc.Item{Key: key, Kind: kind}, at)
		news = true
	} else {
		old := parseBlock(it)
		if news = !it.Posted && !reworded(old, q); !news {
			if q.Label == "" {
				q.Label = old.Label
			}
			if q.Title == "" {
				q.Title = old.Title
			}
			if len(q.Options) == 0 {
				q.Options = old.Options
			}
			if q.Recommendation == "" {
				q.Recommendation = old.Recommendation
			}
		}
		if news || it.Sent {
			// Another question, or this one again after its answer went in.
			it.Draft, it.AnsweredBy, it.Sent = "", "", false
		}
		if kind == ipc.KindBlock {
			it.Kind = kind
		}
	}
	it.Posted = kind == ipc.KindPost
	it.Detail = q.json()
	it.Summary = oneLine(q.summary())
	return it, news
}

// post records a posted question and sends its card (Q21).
func (d *Daemon) post(s *session, in ipc.Item, at time.Time, replay bool) *item {
	q := parseBlock(&item{Detail: in.Detail})
	if q.Question == "" {
		q.Question = in.Summary
	}
	b := blocks.One(q.Question)
	q.Label, q.Title, q.Question = b.Label, b.Title, b.Question
	it, news := d.noteQuestion(s, in.Key, ipc.KindPost, q, at)
	if news {
		d.announce(s, []*item{it}, replay)
	}
	d.refreshCards(s)
	return it
}

// announce sends questions to the phone, unless a mute covers the session or
// they are being replayed.
func (d *Daemon) announce(s *session, its []*item, replay bool) {
	muted := false
	for range its {
		muted = d.noteMuted(s)
	}
	if muted || replay || d.chatID == 0 {
		return
	}
	s.AskedAt = d.now()
	c := &card{}
	for _, it := range its {
		d.leaveCards(s, it)
		c.Qs = append(c.Qs, cardQ{Num: it.Num})
		if n := len(c.Qs); n > 1 && (n > cardQuestions || units(c.text(s, questionMax)) > cardUnits) {
			c.Qs = c.Qs[:n-1]
			d.sendCard(s, c)
			c = &card{Qs: []cardQ{{Num: it.Num}}}
		}
	}
	d.sendCard(s, c)
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }

func (d *Daemon) sendCard(s *session, c *card) {
	s.Cards = append(s.Cards, c)
	chat := d.chatID
	d.send(func(ctx context.Context) {
		d.mu.Lock()
		v := d.cardView(s, c)
		tag, sid, src, moved := s.tag(), s.ID, d.cardSources(s, c), c.moved
		d.mu.Unlock()
		if moved {
			return
		}
		m, err := d.tg.SendMessageMode(ctx, chat, v.text, "HTML", v.kb)
		if err != nil {
			d.noteProblem("telegram: " + err.Error())
			d.cfg.Log.Warn("sending questions", "session", s.Num, "err", err)
			return
		}
		d.mu.Lock()
		c.Msg, c.shown = m.MessageID, v.key()
		d.save()
		d.mu.Unlock()
		d.recordMessage(audit.MessageEntry{
			Op: "send", MsgID: m.MessageID, Kind: "ping", Session: tag, SID: sid, Mode: "HTML",
			Text: v.text, Buttons: buttonLabels(v.kb), Sources: src,
		})
	})
}

func (d *Daemon) cardSources(s *session, c *card) []string {
	var src []string
	for _, q := range c.Qs {
		if it := s.item(q.Num); it != nil {
			src = append(src, d.mask(s, it.sourceJSON()))
		}
	}
	return src
}

// key tells two views apart.
func (v view) key() string {
	k := v.text
	if v.kb != nil {
		for _, r := range v.kb.InlineKeyboard {
			for _, b := range r {
				k += "\n" + b.Text + "\x00" + b.CallbackData
			}
		}
	}
	return k
}

func (s *session) item(num string) *item {
	i := slices.IndexFunc(s.Items, func(it *item) bool { return it.Num == num })
	if i < 0 {
		return nil
	}
	return s.Items[i]
}

// cardAt is the session's card in message msg.
func (s *session) cardAt(msg int64) *card {
	i := slices.IndexFunc(s.Cards, func(c *card) bool { return c.Msg == msg })
	if msg == 0 || i < 0 {
		return nil
	}
	return s.Cards[i]
}

// cardOf is the card with question num.
func (s *session) cardOf(num string) *card {
	i := slices.IndexFunc(s.Cards, func(c *card) bool {
		return slices.ContainsFunc(c.Qs, func(q cardQ) bool { return q.Num == num })
	})
	if i < 0 {
		return nil
	}
	return s.Cards[i]
}

// open are the card's questions that are still pending.
func (c *card) open(s *session) []*item {
	var out []*item
	for _, q := range c.Qs {
		if it := s.item(q.Num); it != nil && q.Done == "" {
			out = append(out, it)
		}
	}
	return out
}

// leaveCards takes a question off the card it is on, as a new one brings it.
func (d *Daemon) leaveCards(s *session, it *item) {
	for _, c := range s.Cards {
		c.Qs = slices.DeleteFunc(c.Qs, func(q cardQ) bool { return q.Num == it.Num })
		c.moved = len(c.Qs) == 0
	}
	d.refreshCards(s)
}

// closeOnCards notes on its card how a question ended.
func (d *Daemon) closeOnCards(s *session, it *item, text string) {
	name := it.Num
	if q := parseBlock(it); q.name() != "" {
		name = q.name()
	}
	for _, c := range s.Cards {
		for i := range c.Qs {
			if c.Qs[i].Num == it.Num {
				c.Qs[i].Done = text
				c.Qs[i].Short = strings.Replace(text, it.Num+" · "+s.label()+" · ", name+" · ", 1)
			}
		}
	}
	d.refreshCards(s)
}

// refreshCards brings the session's cards up to date. A card with nothing
// open is edited one last time and forgotten.
func (d *Daemon) refreshCards(s *session) {
	keep := s.Cards[:0]
	for _, c := range s.Cards {
		d.editCard(s, c)
		if len(c.open(s)) > 0 {
			keep = append(keep, c)
		}
	}
	clear(s.Cards[len(keep):])
	s.Cards = keep
}

// editCard queues an edit. Changes made before it runs go out with it.
func (d *Daemon) editCard(s *session, c *card) {
	if c.queued || c.shown != "" && c.shown == d.cardView(s, c).key() {
		return
	}
	c.queued = true
	chat := d.chatID
	d.send(func(ctx context.Context) {
		d.mu.Lock()
		c.queued = false
		v, msg, shown := d.cardView(s, c), c.Msg, c.shown
		tag, sid, src := s.tag(), s.ID, d.cardSources(s, c)
		d.mu.Unlock()
		if msg == 0 || chat == 0 || v.key() == shown {
			return
		}
		// Until the edit is through, what the card shows isn't known: a
		// change back to what it showed needs an edit of its own.
		d.mu.Lock()
		c.shown = ""
		d.mu.Unlock()
		if err := d.tg.EditMessageTextMode(ctx, chat, msg, v.text, "HTML", v.kb); err != nil {
			d.noteProblem("telegram: " + err.Error())
			d.cfg.Log.Warn("editing questions", "session", s.Num, "err", err)
			return
		}
		d.recordMessage(audit.MessageEntry{
			Op: "edit", MsgID: msg, Kind: "ping", Session: tag, SID: sid, Mode: "HTML",
			Text: v.text, Buttons: buttonLabels(v.kb), Sources: src,
		})
		d.mu.Lock()
		c.shown = v.key()
		d.mu.Unlock()
	})
}

// cardView is a card's message, in Telegram HTML. Questions too long for one
// message are cut, never their buttons.
func (d *Daemon) cardView(s *session, c *card) view {
	if c.moved {
		return view{"↓ Asked again below", nil}
	}
	open := c.open(s)
	var text string
	for _, limit := range []int{questionMax, 1500, 700, 300, 120, 50} {
		if text = d.mask(s, c.text(s, limit)); units(text) <= telegram.MaxText {
			break
		}
	}
	if len(open) == 0 {
		return view{text, nil}
	}
	var rows [][]telegram.InlineKeyboardButton
	for _, it := range open {
		rows = append(rows, d.questionButtons(s, it, len(c.Qs) > 1)...)
	}
	var all []telegram.InlineKeyboardButton
	if len(acceptable(open)) > 1 {
		all = append(all, button("✅ Accept all", d.itemData("ca", s, open[0])))
	}
	if n := len(drafts(s)); n > 0 {
		all = append(all, button("📤 Send "+plural(n, "answer"), "bs:"+s.scope()))
	}
	if len(all) > 0 {
		rows = append(rows, all)
	}
	dismiss := button("✖ Dismiss", d.itemData("dm", s, open[0]))
	if len(open) > 1 {
		dismiss = button("✖ Dismiss all", d.itemData("cd", s, open[0]))
	}
	rows = append(rows, row(dismiss, button("Open "+fmt.Sprint(s.Num), "o:"+s.scope())))
	return view{text, keyboard(rows...)}
}

// text is the card's questions, each cut to limit characters.
func (c *card) text(s *session, limit int) string {
	if len(c.Qs) == 1 {
		q := c.Qs[0]
		it := s.item(q.Num)
		if q.Done != "" || it == nil {
			return htmlEscape(telegram.Clip(q.Done, 300))
		}
		title := "❓ " + it.Num + " · " + s.label()
		if n := parseBlock(it).name(); n != "" {
			title += " · " + n
		}
		return "<b>" + htmlEscape(title) + "</b>\n" + questionHTML(it, limit)
	}
	parts := []string{"<b>" + htmlEscape(fmt.Sprintf("❓ %s · %d questions", s.titled(), len(c.Qs))) + "</b>"}
	for _, q := range c.Qs {
		it := s.item(q.Num)
		if q.Done != "" || it == nil {
			parts = append(parts, htmlEscape(telegram.Clip(q.Short, max(50, min(limit, 300)))))
			continue
		}
		name := parseBlock(it).name()
		if name == "" {
			name = it.Num
		}
		parts = append(parts, "<b>"+htmlEscape(name)+"</b>\n"+questionHTML(it, limit))
	}
	return strings.Join(parts, "\n\n")
}

// questionHTML is a question with its options, recommendation, and what
// became of the answer.
func questionHTML(it *item, limit int) string {
	q := parseBlock(it)
	// Each part is rendered alone, so a code fence left open in one doesn't
	// swallow the next.
	parts := []string{htmlBody(telegram.Clip(q.Question, limit))}
	for i, o := range q.Options {
		parts = append(parts, htmlEscape(fmt.Sprintf("%d. %s", i+1, telegram.Clip(o, min(limit, 200)))))
	}
	if q.Recommendation != "" {
		parts = append(parts, htmlBody("➡️ "+telegram.Clip(q.Recommendation, limit)))
	}
	answer := htmlEscape(telegram.Clip(it.Draft, min(limit, 300)))
	switch {
	case it.sending:
		parts = append(parts, strings.TrimSpace("⏳ Sending: "+answer))
	case it.Sent:
		parts = append(parts, strings.TrimSpace("📤 Sent, waiting for Claude Code: "+answer))
	case it.Blocked != "":
		parts = append(parts, "⚠️ Not sent: "+htmlEscape(telegram.Clip(it.Blocked, 200))+".")
	case it.Draft != "":
		parts = append(parts, "✍️ Your answer: "+answer)
	}
	return strings.Join(parts, "\n")
}

// questionButtons answer one question. A posted question is answered at
// once; answers to closing questions are collected for 📤 Send. With named,
// the buttons say which question they are for.
func (d *Daemon) questionButtons(s *session, it *item, named bool) [][]telegram.InlineKeyboardButton {
	if it.sending || it.Sent {
		return nil
	}
	if it.Blocked != "" {
		r := row(button("🔁 Retry", d.itemData("ir", s, it)))
		if ok, _ := canKeys(s); ok {
			r = append(r, button("📺 Screen", "sc:"+s.scope()))
		}
		return [][]telegram.InlineKeyboardButton{r}
	}
	q := parseBlock(it)
	option, accept, reply := "bo", "ba", "br"
	if it.Kind == ipc.KindPost {
		option, accept, reply = "po", "pk", "px"
	}
	prefix, acceptLabel, replyLabel := "", "✅ Accept", "✍️ Reply…"
	if named {
		prefix = answerLabel(it) + " "
		acceptLabel, replyLabel = "✅ "+answerLabel(it), "✍️ "+answerLabel(it)
	}
	var rows [][]telegram.InlineKeyboardButton
	var r []telegram.InlineKeyboardButton
	for i, o := range q.Options {
		r = append(r, button(telegram.Clip(prefix+o, 40), d.itemData(option, s, it, i+1)))
		if len(r) == 2 {
			rows, r = append(rows, r), nil
		}
	}
	if len(r) > 0 {
		rows = append(rows, r)
	}
	r = nil
	if q.Recommendation != "" {
		r = append(r, button(acceptLabel, d.itemData(accept, s, it)))
	}
	return append(rows, append(r, button(replyLabel, d.itemData(reply, s, it))))
}

// acceptable are the closing questions with a recommendation and no answer
// yet: what ✅ Accept all fills in.
func acceptable(its []*item) []*item {
	var out []*item
	for _, it := range its {
		if it.Kind == ipc.KindBlock && parseBlock(it).Recommendation != "" && it.Draft == "" && !it.sending && !it.Sent {
			out = append(out, it)
		}
	}
	return out
}

// onCardButton handles the buttons that act on a whole card, which they
// name by one of its questions. Called with d.mu held.
func (d *Daemon) onCardButton(s *session, op, num string) string {
	c := s.cardOf(num)
	if c == nil {
		return "Those questions are closed."
	}
	switch op {
	case "ca":
		its := acceptable(c.open(s))
		for _, it := range its {
			it.Draft = accepted
		}
		d.save()
		d.refreshStatus(s)
		return "Accepted " + fmt.Sprint(len(its))
	case "cd":
		its := c.open(s)
		for _, it := range its {
			d.dismissItem(s, it)
		}
		return "Dismissed " + fmt.Sprint(len(its))
	}
	return ""
}
