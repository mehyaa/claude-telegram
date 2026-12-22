package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// outbox holds the Telegram calls to make, in order. It never blocks who
// adds one, because the bridge must never be what stops a session.
type outbox struct {
	mu   sync.Mutex
	q    []func(context.Context)
	wake chan struct{}
}

const (
	outboxMax = 5000 // far more than a long outage collects
	// followBacklog is when followed messages wait their turn: they are the
	// only ones that come in bursts, and must not hold up a ping for long.
	followBacklog = 20
)

func newOutbox() *outbox { return &outbox{wake: make(chan struct{}, 1)} }

func (o *outbox) len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.q)
}

func (o *outbox) push(f func(context.Context)) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.q) >= outboxMax {
		return false
	}
	o.q = append(o.q, f)
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return true
}

func (o *outbox) pop() func(context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.q) == 0 {
		return nil
	}
	f := o.q[0]
	o.q[0] = nil
	o.q = o.q[1:]
	return f
}

// send queues a Telegram call.
func (d *Daemon) send(f func(context.Context)) {
	if !d.out.push(f) {
		d.cfg.Log.Warn("outbox full; dropping a Telegram call")
	}
}

// sendLoop makes the queued calls in order. One that fails for a reason that
// passes is made again before the next, so nothing overtakes it. Shutting
// down doesn't cut a call short, so a ping's message ID is still saved; what
// is queued by then gets a few seconds to go out.
func (d *Daemon) sendLoop(ctx context.Context) {
	call := telegram.Retry(context.WithoutCancel(ctx), ctx.Done())
	for {
		f := d.out.pop()
		if f != nil && ctx.Err() == nil {
			f(call)
			continue
		}
		if ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-d.out.wake:
			}
			continue
		}
		// Shutting down: one try each, while there is time.
		last, cancel := context.WithTimeout(call, 3*time.Second)
		defer cancel()
		for ; f != nil && last.Err() == nil; f = d.out.pop() {
			f(last)
		}
		return
	}
}
