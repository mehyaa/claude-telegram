package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/accounts"
	"github.com/mehyaa/claude-telegram/internal/drive"
	"github.com/mehyaa/claude-telegram/internal/launch"
	"github.com/mehyaa/claude-telegram/internal/screen"
)

// starting is a session ctg has started that hasn't checked in. Claude Code
// can ask things before its first hook runs, such as whether to trust the
// folder, and nobody may be at that terminal. So the session is listed at
// once, and its screen is watched until it joins.
type starting struct {
	New   bool      `json:"new,omitempty"`   // from /new: only then is trust offered (ADR 0003)
	Since time.Time `json:"since"`           // when it started, or was last answered
	Asked string    `json:"asked,omitempty"` // the folder it asks to trust, once the owner has been told
	Told  bool      `json:"told,omitempty"`  // the owner has been told that it doesn't get on

	gone int    // failed reads of its pane in a row
	last string // what its pane showed
}

// startIn is how long a session may take to check in before its screen is
// shown.
const startIn = 15 * time.Second

func (d *Daemon) noteStarting(name, dir, pane, socket string, fresh bool) {
	id := make([]byte, 4)
	rand.Read(id)
	s := d.newSession(hex.EncodeToString(id) + "-starting")
	s.Name, s.Cwd, s.Pane, s.TmuxSocket = name, dir, pane, socket
	s.Starting = &starting{New: fresh, Since: d.now()}
}

// watchStarting looks at the screens of the sessions that are starting.
func (d *Daemon) watchStarting() {
	d.mu.Lock()
	type job struct {
		s    *session
		term drive.Terminal
	}
	var all []job
	for _, s := range d.st.Sessions {
		if s.Starting != nil {
			all = append(all, job{s, d.cfg.Terminal(s.TmuxSocket, s.Pane)})
		}
	}
	d.mu.Unlock()
	for _, j := range all {
		s := j.s
		text, err := j.term.Capture()
		d.mu.Lock()
		if s.Starting != nil && d.byID(s.ID) == s {
			d.lookAtStart(s, text, err)
			d.save()
		}
		d.mu.Unlock()
	}
}

func (d *Daemon) lookAtStart(s *session, text string, err error) {
	st := s.Starting
	if err != nil {
		if st.gone++; st.gone < 3 {
			return
		}
		ref := s.ref()
		d.end(s.ID)
		msg := "⏹ " + ref + " closed before its session started."
		if t := strings.TrimSpace(screen.Plain(st.last)); t != "" {
			msg += " It last showed:\n" + clipRunes(t, 600)
		}
		d.reply(msg, nil)
		return
	}
	st.gone, st.last = 0, text
	if s.driving {
		return
	}
	scr := screen.Parse(text)
	if t := scr.Trust; t != nil && st.New && inside(s.Cwd, t.Folder) {
		if st.Asked != t.Folder {
			st.Asked = t.Folder
			d.record("trust", s.ref(), "asked: "+t.Folder)
			d.sendView(d.trustView(s))
		}
		return
	}
	if st.Told || d.now().Sub(st.Since) < startIn {
		return
	}
	st.Told = true
	if scr.Prompt != nil {
		d.reply("⚠️ "+s.ref()+" runs, and it hasn't checked in. /status shows whether its account has ctg's hooks.", nil)
		return
	}
	d.sendMode(d.screenView(s, text, "It hasn't started yet. This is its screen."), "HTML")
}

// inside reports whether dir is folder or in it.
func inside(dir, folder string) bool {
	rel, err := filepath.Rel(accounts.Target(folder), accounts.Target(dir))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func (d *Daemon) trustView(s *session) view {
	return view{
		fmt.Sprintf("🔐 %s · Claude Code doesn't trust this folder yet:\n%s\n\nWhat is in a trusted folder can run code without asking. Trusting it lasts: it holds for later sessions too.",
			s.ref(), launch.Short(d.home(), s.Starting.Asked)),
		keyboard(row(button("🔐 Trust…", "tq:"+s.scope()), button("✖ Cancel", "tn:"+s.scope()))),
	}
}

// onTrust handles the buttons of the trust question. Trusting takes two taps.
func (d *Daemon) onTrust(s *session, op string, msg int64) string {
	folder := s.Starting.Asked
	if op == "tn" {
		d.edit(msg, view{"✖ " + s.ref() + " · not trusted", nil})
		d.stopStarting(s)
		return ""
	}
	if folder == "" || !s.Starting.New {
		return "It isn't asking that any more."
	}
	short := launch.Short(d.home(), folder)
	if op == "tq" {
		d.edit(msg, view{"🔐 " + s.ref() + " · Trust " + short + " for good?", keyboard(
			row(button("✅ Yes, trust it", "ty:"+s.scope()), button("✖ Cancel", "tn:"+s.scope())),
		)})
		return ""
	}
	ref := s.ref()
	if !d.drive(s, "trust", func(dr *drive.Driver) error { return dr.Trust(folder) }, func(err error) {
		if s.Starting != nil {
			s.Starting.Since, s.Starting.Told = d.now(), false
		}
		if err != nil {
			d.record("refused", ref, "trust "+folder+": "+err.Error())
			d.edit(msg, view{"⚠️ " + ref + " · " + short + " wasn't trusted: " + err.Error() + ".", nil})
			d.showScreen(s, 0, "")
			return
		}
		d.edit(msg, view{"🔐 " + ref + " · trusted " + short + ". It is starting.", nil})
	}) {
		return "Keys are being pressed there already."
	}
	d.record("trust", ref, folder)
	return ""
}

// stopStarting closes the pane of a session that hasn't checked in.
func (d *Daemon) stopStarting(s *session) {
	ref := s.ref()
	if _, err := d.tmuxOn(s.TmuxSocket, "kill-pane", "-t", s.Pane); err != nil {
		d.noteProblem("tmux: " + err.Error())
		d.reply("Couldn't close "+ref+": "+err.Error()+".", nil)
		return
	}
	d.end(s.ID)
	d.record("end", ref, "closed while starting")
	d.reply("🛑 Closed "+ref+".", nil)
}
