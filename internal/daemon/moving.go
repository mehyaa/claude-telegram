package daemon

import (
	"slices"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
)

// A session that goes to the background ends, and a copy with another ID
// starts. One that is brought back ends too, and starts again with its ID. In
// between it is kept here, so its number, questions, mute, and follow survive.
type moving struct {
	Session  *session  `json:"session"`
	At       time.Time `json:"at"`
	Selected bool      `json:"selected,omitempty"`
	Mute     *span     `json:"mute,omitempty"`
	Follow   *follow   `json:"follow,omitempty"`
}

// numWas is the number of a session that ended.
type numWas struct {
	Num int       `json:"num"`
	At  time.Time `json:"at"`
}

const (
	moveTime = time.Minute    // how long a moving session is waited for
	keepNum  = 24 * time.Hour // how long a resumed session gets its number back
)

// leave takes a session that is about to start again elsewhere off the list.
// Its dialogs went away with its process; its questions stay open.
func (d *Daemon) leave(s *session) {
	d.closeItems(s, func(it *item) bool { return !isQuestion(it) })
	d.flushFollowSession(s, true)
	m := &moving{Session: s, At: d.now(), Selected: d.st.Selected == s.ID, Mute: d.st.Mute.Sessions[s.ID], Follow: d.followOf(s.ID)}
	d.removeFollow(s.ID)
	d.drop(s)
	d.st.Moving = append(d.st.Moving, m)
}

// arrive puts a moving session back when in is where it went, and returns it.
func (d *Daemon) arrive(in ipc.Session) *session {
	i := slices.IndexFunc(d.st.Moving, func(m *moving) bool {
		// A copy that had no turn in the background can't be resumed, so then
		// it is the session from before that comes back.
		return m.Session.ID == in.ID || slices.Contains(m.Session.Was, in.ID) || in.From != "" && m.Session.ID == in.From
	})
	if i < 0 {
		return nil
	}
	m := d.st.Moving[i]
	d.st.Moving = slices.Delete(d.st.Moving, i, i+1)
	d.putBack(m)
	return m.Session
}

func (d *Daemon) putBack(m *moving) {
	s := m.Session
	d.addSession(s)
	if m.Selected && d.st.Selected == "" {
		d.st.Selected = s.ID
	}
	if m.Mute != nil {
		if d.st.Mute.Sessions == nil {
			d.st.Mute.Sessions = map[string]*span{}
		}
		d.st.Mute.Sessions[s.ID] = m.Mute
	}
	if m.Follow != nil {
		d.st.Follows = append(d.st.Follows, m.Follow)
	}
}

// settle ends the sessions that didn't start again in time.
func (d *Daemon) settle() {
	now := d.now()
	var late []*moving
	d.st.Moving = slices.DeleteFunc(d.st.Moving, func(m *moving) bool {
		if now.Sub(m.At) < moveTime {
			return false
		}
		late = append(late, m)
		return true
	})
	for _, m := range late {
		d.putBack(m)
		d.end(m.Session.ID)
	}
	for id, n := range d.st.Nums {
		if now.Sub(n.At) > keepNum {
			delete(d.st.Nums, id)
		}
	}
}
