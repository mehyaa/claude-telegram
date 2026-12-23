package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/cron"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// wake is a scheduled wake-up of an idle session.
type wake struct {
	ipc.Wake
	At time.Time `json:"at,omitzero"` // a one-off's time; a repeating one's is worked out anew
}

const showWakes = 3

func (s *session) setWakes(in []ipc.Wake, now time.Time) {
	s.Wakes = nil
	for _, w := range in {
		n := wake{Wake: w}
		if c, err := cron.Parse(w.Schedule); err == nil && !w.Recurring {
			// Worked out once: when its time has passed, the same date next
			// year would match.
			n.At = c.Next(now.Local())
		}
		s.Wakes = append(s.Wakes, n)
	}
}

// next is when the wake-up is due after now; zero when that isn't known.
func (w wake) next(now time.Time) time.Time {
	if !w.Recurring {
		return w.At
	}
	c, err := cron.Parse(w.Schedule)
	if err != nil {
		return time.Time{}
	}
	return c.Next(now.Local())
}

// wakeLines say when the session wakes itself and what for, the soonest
// first.
func (d *Daemon) wakeLines(s *session) string {
	now := d.now()
	ws := slices.Clone(s.Wakes)
	slices.SortStableFunc(ws, func(a, b wake) int {
		x, y := a.next(now), b.next(now)
		switch {
		case x.IsZero() && y.IsZero():
			return 0
		case x.IsZero():
			return 1
		case y.IsZero():
			return -1
		}
		return x.Compare(y)
	})
	var lines []string
	for i, w := range ws {
		if i == showWakes {
			lines = append(lines, fmt.Sprintf("… and %d more", len(ws)-i))
			break
		}
		l := "⏰ wakes "
		switch at := w.next(now); {
		case at.IsZero():
			l += "on schedule " + telegram.Clip(oneLine(w.Schedule), 40)
		case !at.After(now):
			l += "any moment"
		default:
			l += d.clock(at)
		}
		if w.Recurring {
			l += ", repeats"
		}
		if p := oneLine(d.mask(s, w.Prompt)); p != "" {
			l += " · " + telegram.Clip(p, 80)
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}
