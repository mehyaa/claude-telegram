package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/form"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// Claude Code doesn't draw an MCP server's form while its Elicitation hook
// waits, and Esc then stops the whole turn. So the hook only waits while
// nobody is at the terminal, and ends without an answer to have it drawn.

const (
	formPoll = time.Second
	// formWait is how long a form is kept from a terminal ctg can't see, which
	// is any outside tmux.
	formWait = 2 * time.Minute
	// maxChoices is how many options get buttons; more are typed.
	maxChoices = 12
)

func isForm(it *item) bool { return it.Kind == ipc.KindForm }

// typedField reports whether the form is a single field that is typed.
func typedField(it *item) bool {
	r, fields, err := formOf(it)
	return err == nil && r.Mode != "url" && len(fields) == 1 && fields[0].Kind != form.Bool && len(fields[0].Options) == 0
}

func formOf(it *item) (r form.Request, fields []form.Field, err error) {
	if err = json.Unmarshal(it.Detail, &r); err == nil && r.Mode != "url" {
		fields, err = form.Parse(r.Schema)
	}
	return r, fields, err
}

// startForm notes the form's defaults, and hands one that a chat can't fill
// in to the terminal.
func (d *Daemon) startForm(s *session, it *item) {
	r, fields, err := formOf(it)
	if err != nil {
		d.handBack(s, it, err.Error())
		return
	}
	if r.Mode == "url" {
		return
	}
	it.form = map[string]any{}
	for _, f := range fields {
		if f.Default != nil {
			it.form[f.Name] = f.Default
		}
	}
}

// formGoesBack hands a waiting form to the terminal when the owner is there,
// or would not hear of it on the phone.
func (d *Daemon) formGoesBack(s *session, it *item) {
	switch {
	case it.waiter == nil || it.closed:
	case d.chatID == 0 || d.pingsMuted(s):
		d.handBack(s, it, "pings are muted")
	case s.Pane != "" && d.cfg.ClientActive != nil && d.cfg.ClientActive(s.TmuxSocket, s.Pane, d.now()):
		d.handBack(s, it, "you were at the terminal, so it opened there")
	case s.Pane == "" && s.Job == "" && !d.now().Before(it.Added.Add(formWait)):
		d.handBack(s, it, "it waited here for 2 minutes, then opened there")
	}
}

func (d *Daemon) handBack(s *session, it *item, why string) {
	it.release(nil)
	it.Blocked = why
	for _, msg := range it.views {
		d.showItem(s, it, msg)
	}
	d.save()
}

// formDone closes the form that was answered in the terminal. The hook names
// the server only, and a link's ID.
func (d *Daemon) formDone(s *session, server, id, note string) {
	i := slices.IndexFunc(s.Items, func(it *item) bool {
		if !isForm(it) || it.waiter != nil {
			return false
		}
		r, _, _ := formOf(it)
		return r.Server == server && r.ID == id
	})
	if i >= 0 {
		d.closeAt(s, i, note)
	}
}

// closeForms closes forms that were left to the terminal: the turn is over,
// so they are too.
func (d *Daemon) closeForms(s *session, note string) {
	for i := len(s.Items) - 1; i >= 0; i-- {
		if it := s.Items[i]; isForm(it) && it.waiter == nil && !s.hasTask(it.Agent) {
			d.closeAt(s, i, note)
		}
	}
}

func (d *Daemon) formText(it *item) string {
	r, fields, err := formOf(it)
	var b strings.Builder
	fmt.Fprintf(&b, "MCP server “%s” asks:\n%s\n", telegram.Clip(oneLine(r.Server), 60), telegram.Clip(r.Message, 1000))
	if r.Mode == "url" {
		_, note := form.Link(r.URL)
		fmt.Fprintf(&b, "\nIt wants you to open this address:\n%s\n", telegram.Clip(r.URL, 1500))
		if note != "" {
			b.WriteString("\n" + note + "\n")
		}
		return b.String()
	}
	if err != nil {
		return b.String()
	}
	for i := range fields {
		f := &fields[i]
		val, set := it.form[f.Name]
		shown := "not set"
		if set {
			shown = "✓ " + telegram.Clip(oneLine(f.Show(val)), 200)
		}
		star := ""
		if f.Required {
			star = "*"
		}
		fmt.Fprintf(&b, "\n%s%s: %s", telegram.Clip(oneLine(f.Label), 80), star, shown)
		if h := strings.Join(slices.DeleteFunc([]string{telegram.Clip(oneLine(f.Help), 150), f.Limits()}, func(s string) bool { return s == "" }), " · "); h != "" {
			b.WriteString("\n   " + h)
		}
		if len(f.Options) > maxChoices {
			var names []string
			for _, o := range f.Options {
				names = append(names, o.Label)
			}
			b.WriteString("\n   One of: " + telegram.Clip(strings.Join(names, ", "), 400))
		}
	}
	b.WriteString("\n\n* is required.")
	return b.String()
}

func (d *Daemon) formButtons(s *session, it *item) (rows [][]telegram.InlineKeyboardButton) {
	r, fields, _ := formOf(it)
	decline := button("🚫 Decline", d.itemData("fd", s, it))
	if r.Mode == "url" {
		if can, _ := form.Link(r.URL); can {
			rows = append(rows,
				row(telegram.InlineKeyboardButton{Text: "🔗 Open", URL: r.URL}),
				row(button("✅ I opened it", d.itemData("fe", s, it)), decline))
		} else {
			rows = append(rows, row(decline))
		}
	}
	for i := range fields {
		f := &fields[i]
		name := ""
		if len(fields) > 1 {
			name = telegram.Clip(oneLine(f.Label), 16) + ": "
		}
		val := it.form[f.Name]
		var bs []telegram.InlineKeyboardButton
		add := func(label string, on bool, n int) {
			if on {
				label = "✓ " + label
			}
			bs = append(bs, button(telegram.Clip(label, 40), d.itemData("fo", s, it, i, n)))
		}
		switch {
		case f.Kind == form.Bool:
			add(name+"yes", val == true, 1)
			add(name+"no", val == false, 0)
		case len(f.Options) > 0 && (len(f.Options) <= maxChoices || f.Kind == form.Many):
			picks, _ := val.([]string)
			for n, o := range f.Options {
				add(name+oneLine(o.Label), val == o.Value || slices.Contains(picks, o.Value), n)
			}
		default:
			bs = append(bs, button("✍️ "+telegram.Clip(oneLine(f.Label), 30)+"…", d.itemData("fx", s, it, i)))
		}
		for len(bs) > 0 {
			n := min(2, len(bs))
			rows = append(rows, bs[:n:n])
			bs = bs[n:]
		}
	}
	if r.Mode != "url" {
		rows = append(rows, row(button("📤 Send", d.itemData("fe", s, it)), decline))
	}
	if s.Job == "" {
		rows = append(rows, row(button("🖥 Open in the terminal", d.itemData("fh", s, it))))
	}
	return rows
}

// onForm handles a form's buttons. The returned text is a toast.
func (d *Daemon) onForm(s *session, it *item, op string, i, n int, msg int64) string {
	r, fields, err := formOf(it)
	if err != nil {
		return ""
	}
	if it.form == nil {
		it.form = map[string]any{}
	}
	switch op {
	case "fd":
		d.decideForm(s, it, "declined", ipc.Decision{Behavior: ipc.Deny})
	case "fh":
		d.handBack(s, it, "you sent it there")
	case "fe":
		if r.Mode == "url" {
			d.decideForm(s, it, "opened", ipc.Decision{Behavior: ipc.Allow})
			return ""
		}
		if why := form.Missing(fields, it.form); why != "" {
			return telegram.Clip(why+".", 190)
		}
		vals, _ := json.Marshal(it.form)
		var parts []string
		for _, f := range fields {
			if v, ok := it.form[f.Name]; ok {
				parts = append(parts, oneLine(f.Label)+" → "+oneLine(f.Show(v)))
			}
		}
		d.decideForm(s, it, "answered: "+strings.Join(parts, "; "), ipc.Decision{Behavior: ipc.Allow, Content: vals})
	case "fo", "fx":
		if i < 0 || i >= len(fields) {
			return ""
		}
		f := &fields[i]
		if op == "fx" {
			how := "."
			if l := f.Limits(); l != "" {
				how = ", " + l + "."
			}
			if !f.Required {
				how += " Send - to leave it empty."
			}
			d.askFor(s, it, "field", i, "✍️ Type "+telegram.Clip(oneLine(f.Label), 80)+how+" /cancel to stop.")
			return ""
		}
		if f.Kind != form.Bool && (n < 0 || n >= len(f.Options)) {
			return ""
		}
		var v any = n == 1
		switch f.Kind {
		case form.Many:
			picks, _ := it.form[f.Name].([]string)
			var next []string // in the form's order
			for k, o := range f.Options {
				if slices.Contains(picks, o.Value) != (k == n) {
					next = append(next, o.Value)
				}
			}
			v = next
		case form.One:
			v = f.Options[n].Value
		}
		if picks, many := v.([]string); many && len(picks) == 0 || !many && !f.Required && it.form[f.Name] == v {
			delete(it.form, f.Name) // tapped again
		} else {
			it.form[f.Name] = v
		}
		d.showItem(s, it, msg)
	}
	return ""
}

// takeField takes a typed value, or says why it can't be and asks again.
func (d *Daemon) takeField(s *session, it *item, i int, text string) {
	_, fields, err := formOf(it)
	if err != nil || i < 0 || i >= len(fields) {
		return
	}
	if it.form == nil {
		it.form = map[string]any{}
	}
	f := &fields[i]
	if text = strings.TrimSpace(text); text == "-" && !f.Required {
		delete(it.form, f.Name)
	} else {
		v, err := f.Take(text)
		if err != nil {
			d.askFor(s, it, "field", i, "⚠️ "+telegram.Clip(oneLine(f.Label), 80)+": "+err.Error()+". Type it again, or /cancel.")
			return
		}
		it.form[f.Name] = v
	}
	d.showItem(s, it, 0)
}

// decideForm answers a form through its hook. Nothing reports what becomes of
// it, so the item closes now.
func (d *Daemon) decideForm(s *session, it *item, what string, dec ipc.Decision) {
	it.release(&dec)
	it.AnsweredBy = "telegram"
	d.record("answer", s.ref(), it.Num+" "+what)
	if i := slices.Index(s.Items, it); i >= 0 {
		d.closeAt(s, i, what)
	}
	d.noteIdle(s, false)
}
