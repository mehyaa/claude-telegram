package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// origin is what a message in the paired chat is about, so a reply to it
// finds its way. It holds the session's ID: its number may be another's by
// the time the reply comes.
type origin struct {
	Session string // session ID
	Item    string // the key of the one pending item it shows
}

// origins knows the messages of the last two weeks. The messages log keeps
// them across a restart.
type origins struct {
	mu sync.Mutex
	m  map[int64]origin
}

// note takes a sent or an edited message. An edit that leaves no buttons
// ends what the message showed, and says nothing of another session.
func (o *origins) note(e audit.MessageEntry) {
	if e.MsgID == 0 || e.SID == "" && e.Op == "edit" && len(e.Buttons) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if e.SID == "" {
		delete(o.m, e.MsgID)
		return
	}
	if o.m == nil {
		o.m = map[int64]origin{}
	}
	o.m[e.MsgID] = origin{e.SID, e.Item}
}

func (o *origins) get(msg int64) (origin, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	f, ok := o.m[msg]
	return f, ok
}

// load reads the messages log.
func (o *origins) load(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		var e audit.MessageEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			o.note(e)
		}
	}
	if err == nil {
		err = sc.Err()
	}
	return err
}

var scopeRE = regexp.MustCompile(`^\d+\.[^.]+$`)

// originOf tells what a message is about from its buttons: the session all
// of them name, and the item. A list of several sessions is about none.
func (d *Daemon) originOf(kb *telegram.InlineKeyboardMarkup) origin {
	if kb == nil {
		return origin{}
	}
	var s *session
	var items []*item
	for _, r := range kb.InlineKeyboard {
		for _, b := range r {
			parts := strings.Split(b.CallbackData, ":")
			if len(parts) < 2 || !scopeRE.MatchString(parts[1]) {
				continue
			}
			o, ok := d.scopeArg(parts)
			if !ok || s != nil && o != s {
				return origin{}
			}
			s = o
			if len(parts) > 2 {
				if it := s.item(parts[2]); it != nil && !slices.Contains(items, it) {
					items = append(items, it)
				}
			}
		}
	}
	if s == nil {
		return origin{}
	}
	if len(items) == 1 {
		return origin{s.ID, items[0].Key}
	}
	return origin{Session: s.ID}
}

// target is where a reply goes. why says why it goes nowhere.
type target struct {
	s     *session
	items []*item // the open items the message shows
	why   string
}

// repliedTo finds what m replies to; nil when it is not a reply to one of
// the bot's messages.
func (d *Daemon) repliedTo(m *telegram.Message) *target {
	to := m.ReplyTo
	if to == nil || to.From != nil && !to.From.IsBot {
		return nil
	}
	from, ok := d.origins.get(to.MessageID)
	if !ok {
		return &target{why: "That message isn't about one session, or it is too old to tell, so nothing was sent. Send the text without replying and it goes to the selected session."}
	}
	s := d.byOldID(from.Session)
	if s == nil {
		return &target{why: "The session that message is from has ended, so nothing was sent."}
	}
	t := &target{s: s}
	if c := s.cardAt(to.MessageID); c != nil {
		t.items = c.open(s)
	} else if i := slices.IndexFunc(s.Items, func(it *item) bool { return it.Key == from.Item }); i >= 0 {
		t.items = s.Items[i : i+1 : i+1]
	}
	return t
}

// byOldID finds a session by the ID it has, or had before a /clear.
func (d *Daemon) byOldID(id string) *session {
	if s := d.byID(id); s != nil {
		return s
	}
	for _, s := range d.st.Sessions {
		if slices.Contains(s.Was, id) {
			return s
		}
	}
	return nil
}

// takeReply sends a reply's text to the session, or to the question, it
// replies to. The selection stays.
func (d *Daemon) takeReply(t *target, text string) {
	if t.why != "" {
		d.reply(t.why, nil)
		return
	}
	s := t.s
	if len(t.items) == 0 {
		d.tell(s, text)
		return
	}
	if len(t.items) > 1 {
		// Sent as it is: an answer that starts with a question's name
		// closes that question, and Claude can make sense of the rest.
		if !answersSome(t.items, text) {
			d.say(s, "That message has several questions, so they stay open. An answer that starts with a question's name, such as "+answerLabel(t.items[0])+":, closes it.")
		}
		d.tell(s, text)
		return
	}
	it := t.items[0]
	if it.sending || it.decided || it.Sent {
		d.say(s, "Still answering "+it.Num+", so that was not sent.")
		return
	}
	if why := d.whyNotAnswer(s, it); why != "" {
		d.say(s, "Answer "+it.Num+" in the terminal: "+why+".")
		return
	}
	switch {
	case it.Kind == ipc.KindPost:
		d.reply1(s, it, text)
	case it.Kind == ipc.KindBlock:
		others := len(drafts(s)) > 0
		it.Draft = oneLine(text)
		d.save()
		if others {
			d.showStatus(s, true) // they wait for 📤 Send, and so does this one
			return
		}
		if why := d.sendBlocks(s); why != "" {
			d.say(s, why+".")
			d.showStatus(s, true)
		}
	case it.Kind == ipc.KindQuestion && len(parseAsk(it.Detail).Questions) == 1:
		d.takeItemText(s, it, "other", 0, text)
	case isForm(it) && typedField(it):
		d.takeItemText(s, it, "field", 0, text)
	default:
		// "Yes" and "no" are too easily misread for a permission or a plan.
		d.say(s, it.Num+" needs a button, so your text was not sent.")
		d.showItem(s, it, 0)
	}
}

func answersSome(its []*item, text string) bool {
	for _, a := range parseAnswers(text) {
		for _, it := range its {
			if a.name == it.Num || a.name == strings.ToUpper(answerLabel(it)) {
				return true
			}
		}
	}
	return false
}
