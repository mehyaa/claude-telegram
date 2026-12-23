package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
)

// waiter is a PermissionRequest hook waiting beside its open dialog. What is
// put in ends the wait: the owner's decision, or nil when the dialog closed
// another way. The hook doesn't notice that by itself, and Claude Code leaves
// it running (probe/hookwait.md).
type waiter struct{ in chan *ipc.Decision }

// release ends the wait of an item's hook, if there is one. Called with d.mu
// held, like everything that touches a waiter.
func (it *item) release(dec *ipc.Decision) {
	if it.waiter != nil {
		it.waiter.in <- dec // has room for the one value it ever gets
		it.waiter = nil
	}
}

// serveAsk keeps a hook's connection until its dialog is answered or closed.
// When the daemon stops, the connection drops and the hook leaves the dialog
// to the terminal.
func (d *Daemon) serveAsk(ctx context.Context, c net.Conn, req ipc.Request) {
	enc := json.NewEncoder(c)
	d.mu.Lock()
	s := d.byID(req.SessionID)
	if s == nil || req.Item == nil || req.Item.Key == "" {
		d.mu.Unlock()
		enc.Encode(ipc.Response{Error: fmt.Sprintf("no session %q, or no item with a key", req.SessionID)})
		return
	}
	it := d.attach(s, *req.Item)
	w := it.waiter
	var poll <-chan time.Time
	if isForm(it) {
		t := time.NewTicker(formPoll)
		defer t.Stop()
		poll = t.C
		d.startForm(s, it)
		d.formGoesBack(s, it)
	}
	d.noteIdle(s, false)
	d.save()
	num := it.Num
	d.mu.Unlock()

	c.SetDeadline(time.Time{})
	gone := make(chan struct{})
	go func() {
		io.Copy(io.Discard, c) // the hook sends nothing more; this ends when it does
		close(gone)
	}()
	err := enc.Encode(ipc.Response{OK: true, Item: num})
	for waiting := err == nil; waiting; {
		select {
		case dec := <-w.in:
			if err = enc.Encode(ipc.Response{OK: true, Decision: dec}); err == nil || dec == nil {
				return
			}
			waiting = false
		case <-poll:
			d.mu.Lock()
			d.formGoesBack(s, it)
			d.mu.Unlock()
		case <-ctx.Done():
			return
		case <-gone:
			waiting = false
		}
	}

	// The hook ended first, or the answer didn't reach it.
	d.mu.Lock()
	defer d.mu.Unlock()
	if it.closed || it.waiter != nil && it.waiter != w {
		return
	}
	it.waiter, it.decided, it.AnsweredBy, it.lost = nil, false, "", true
	if isForm(it) { // Esc stopped the turn, and the form with it
		if i := slices.Index(s.Items, it); i >= 0 {
			d.closeAt(s, i, "cancelled")
			d.noteIdle(s, false)
			d.save()
		}
		return
	}
	for _, msg := range it.views {
		d.showItem(s, it, msg)
	}
	d.save()
}

// attach finds the item for a dialog whose hook waits, or adds it. PreToolUse
// has reported a question and a plan already, under their tool_use_id, which
// PermissionRequest doesn't know.
func (d *Daemon) attach(s *session, in ipc.Item) *item {
	free := func(it *item) bool {
		return isDialog(it) && it.waiter == nil && !it.decided && !it.lost && it.Tool == in.Tool && it.Agent == in.Agent
	}
	i := slices.IndexFunc(s.Items, func(it *item) bool {
		return free(it) && (it.baseKey() == in.Key || ipc.PermKey(it.Tool, it.Detail) == in.Key)
	})
	if i < 0 && in.Kind != ipc.KindPermission && in.Kind != ipc.KindForm {
		// The newest: PreToolUse runs right before, and an older one may be
		// left from a dialog whose hook ended.
		for i = len(s.Items) - 1; i >= 0 && !free(s.Items[i]); i-- {
		}
	}
	var it *item
	if i >= 0 {
		it = s.Items[i]
	} else {
		// The same call can be waiting twice, say from two subagents.
		key := in.Key
		for n := 2; slices.ContainsFunc(s.Items, func(it *item) bool { return it.Key == in.Key }); n++ {
			in.Key = fmt.Sprintf("%s#%d", key, n)
		}
		it = d.addItem(s, in, time.Time{}, false)
	}
	it.waiter = &waiter{in: make(chan *ipc.Decision, 1)}
	it.Detail = in.Detail // what an answer has to give back
	for _, msg := range it.views {
		d.showItem(s, it, msg)
	}
	return it
}

// baseKey is the item's key without what tells equal calls apart.
func (it *item) baseKey() string {
	k, _, _ := strings.Cut(it.Key, "#")
	return k
}

// decide answers a dialog through its waiting hook. what says how, for the
// views and the audit log. Called with d.mu held.
func (d *Daemon) decide(s *session, it *item, what string, dec ipc.Decision) {
	it.release(&dec)
	it.decided, it.how, it.AnsweredBy = true, what, "telegram"
	it.decidedAt, it.allowed = d.now(), dec.Behavior == ipc.Allow
	d.record("answer", s.ref(), it.Num+" "+what)
	d.editViews(it, fmt.Sprintf("📤 %s · %s · sent from Telegram (%s). Waiting for Claude Code.", it.Num, s.label(), what))
}

// answered is a question's input with the owner's answers in it.
func answered(detail json.RawMessage, answers map[string]string) json.RawMessage {
	var in map[string]json.RawMessage
	if json.Unmarshal(detail, &in) != nil || in == nil {
		return detail
	}
	in["answers"], _ = json.Marshal(answers)
	b, err := json.Marshal(in)
	if err != nil {
		return detail
	}
	return b
}
