package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// bundle is a ping that grows while more of the same comes in, so that three
// sessions that hit one limit make one sound.
type bundle struct {
	Key      string    `json:"key"`
	Msg      int64     `json:"msg,omitempty"` // 0 while it is being sent
	At       time.Time `json:"at"`
	Until    time.Time `json:"until"` // nothing is added after this
	Head     string    `json:"head"`
	Lines    []string  `json:"lines"`
	Sessions []string  `json:"sessions"` // their IDs

	dirty bool // it grew while it was being sent
}

const bundleLines = 12

// tellBundled sends head and a line about s, or adds the line to the message
// with the same key that is younger than window.
func (d *Daemon) tellBundled(s *session, key, head, line string, window time.Duration) {
	if d.chatID == 0 {
		return
	}
	now := d.now()
	d.st.Bundles = slices.DeleteFunc(d.st.Bundles, func(b *bundle) bool { return now.After(b.Until) })
	i := slices.IndexFunc(d.st.Bundles, func(b *bundle) bool { return b.Key == key })
	if i < 0 {
		b := &bundle{Key: key, At: now, Until: now.Add(window), Head: head, Lines: []string{line}, Sessions: []string{s.ID}}
		d.st.Bundles = append(d.st.Bundles, b)
		d.sendBundle(b)
		return
	}
	b := d.st.Bundles[i]
	if !slices.Contains(b.Sessions, s.ID) {
		b.Sessions = append(b.Sessions, s.ID)
	}
	if slices.Contains(b.Lines, line) {
		return
	}
	b.Lines = append(b.Lines, line)
	if b.Msg == 0 {
		b.dirty = true
		return
	}
	d.edit(b.Msg, d.bundleView(b))
}

func (d *Daemon) sendBundle(b *bundle) {
	chat, v := d.chatID, d.bundleView(b)
	from := d.originOf(v.kb)
	d.send(func(ctx context.Context) {
		m, err := d.tg.SendMessage(ctx, chat, v.text, v.kb)
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			d.noteProblem("telegram: " + err.Error())
			d.cfg.Log.Warn("sending a message", "err", err)
			d.st.Bundles = slices.DeleteFunc(d.st.Bundles, func(o *bundle) bool { return o == b })
			return
		}
		d.recordMessage(audit.MessageEntry{Op: "send", MsgID: m.MessageID, Kind: "ping", SID: from.Session, Text: v.text, Buttons: buttonLabels(v.kb)})
		b.Msg = m.MessageID
		if b.dirty {
			b.dirty = false
			d.edit(b.Msg, d.bundleView(b))
		}
		d.save()
	})
}

func (d *Daemon) bundleView(b *bundle) view {
	lines := b.Lines
	if n := len(lines) - bundleLines; n > 0 {
		lines = append(slices.Clone(lines[:bundleLines]), fmt.Sprintf("… and %d more", n))
	}
	var r []telegram.InlineKeyboardButton
	for _, id := range b.Sessions {
		if s := d.byOldID(id); s != nil && len(r) < 8 {
			r = append(r, button("Open "+fmt.Sprint(s.Num), "o:"+s.scope()))
		}
	}
	v := view{telegram.Clip(b.Head+"\n"+strings.Join(lines, "\n"), 4000), nil}
	if len(r) > 0 {
		v.kb = keyboard(r)
	}
	return v
}
