package daemon

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mehyaa/claude-telegram/internal/drive"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/screen"
	"github.com/mehyaa/claude-telegram/internal/transcript"
)

// Claude Code updates itself, and ctg depends on things it doesn't document.
// So the first real uses on each version are watched, one path at a time: a
// dialog of each kind answered through its hook (the item kinds), text typed
// into the prompt, and the transcript. A path that has worked once on a
// version isn't doubted on it again.
const (
	pathTyping     = "typing"
	pathTranscript = "transcript"

	works = "works"

	// actIn is how long Claude Code may take to act on an answer, or a hook
	// to join its dialog, before that counts as not working.
	actIn = 30 * time.Second
	// turnIn is how long after Stop a turn's lines may take to be written.
	turnIn = time.Minute
)

var pathNames = map[string]string{
	ipc.KindQuestion: "questions", ipc.KindPermission: "permission prompts", ipc.KindPlan: "plans",
}

// pathWorks notes that a path works on the session's version. Called with
// d.mu held, like all of these.
func (d *Daemon) pathWorks(s *session, path string) {
	if s.Version == "" {
		return
	}
	if d.st.Claude == nil {
		d.st.Claude = map[string]map[string]string{}
	}
	if d.st.Claude[s.Version] == nil {
		d.st.Claude[s.Version] = map[string]string{}
	}
	d.st.Claude[s.Version][path] = works
	delete(d.misses, s.Version+" "+path)
}

// pathFails counts a failure of a path. The owner hears of it once per
// version, after limit failures in a row and only if it hasn't worked there.
func (d *Daemon) pathFails(s *session, path string, limit int, what, instead string) {
	if s.Version == "" || d.st.Claude[s.Version][path] != "" {
		return
	}
	k := s.Version + " " + path
	d.misses[k]++
	if d.misses[k] < limit {
		return
	}
	d.pathWorks(s, path) // makes the maps
	d.st.Claude[s.Version][path] = what
	d.record("incompatible", s.ref(), "Claude Code "+s.Version+": "+what)
	d.reply(fmt.Sprintf("⚠️ ctg may not work fully with Claude Code %s: %s. %s /status shows this until it works.", s.Version, what, instead), nil)
}

// brokenPaths is what doesn't work on a version, for /status.
func (d *Daemon) brokenPaths(version string) []string {
	var out []string
	for _, what := range d.st.Claude[version] {
		if what != works {
			out = append(out, what)
		}
	}
	slices.Sort(out)
	return out
}

// checkClaude looks for answers Claude Code didn't act on, dialogs no hook
// joined, and turns whose lines never came.
func (d *Daemon) checkClaude() {
	now := d.now()
	for _, s := range d.st.Sessions {
		for _, it := range s.Items {
			switch {
			case !isDialog(it) || it.judged:
			case it.decided && now.Sub(it.decidedAt) >= actIn:
				d.checkDecided(s, it)
			case !it.decided && it.waiter == nil && !it.lost && it.Kind != ipc.KindPermission &&
				it.Added.After(d.booted) && now.Sub(it.Added) >= actIn:
				it.judged = true
				d.pathFails(s, it.Kind, 2, "it opens "+pathNames[it.Kind]+" that ctg can't answer", "Answer them in the terminal or with 📺 Screen.")
			}
		}
		if !s.stopAt.IsZero() && now.Sub(s.stopAt) >= turnIn {
			s.stopAt, s.heard, s.ended = time.Time{}, false, false
			d.pathFails(s, pathTranscript, 3, "its transcript isn't written as expected", "Finished turns, closed dialogs and Follow may be missed.")
		}
	}
}

// checkDecided judges an answer whose dialog hasn't been seen to close. An
// allowed command may still be running, so for that the screen has to tell.
func (d *Daemon) checkDecided(s *session, it *item) {
	if it.Kind != ipc.KindPermission || !it.allowed {
		d.ignored(s, it, 1)
		return
	}
	others := func() bool {
		return slices.ContainsFunc(s.Items, func(o *item) bool { return o != it && isDialog(o) })
	}
	if ok, _ := d.canType(s); !ok || others() || s.driving {
		return
	}
	it.judged = true
	term := d.cfg.Terminal(s.TmuxSocket, s.Pane)
	go func() {
		text, err := term.Capture()
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil || it.closed || !it.decided || others() {
			it.judged = false // look again later
			return
		}
		if screen.Parse(text).Prompt != nil {
			d.pathWorks(s, it.Kind)
		} else {
			// The transcript view hides the prompt box too.
			d.ignored(s, it, 2)
		}
		d.save()
	}()
}

// ignored gives an item whose answer had no effect back to the terminal.
func (d *Daemon) ignored(s *session, it *item, limit int) {
	it.judged, it.lost, it.ignored = true, true, true
	it.decided, it.AnsweredBy = false, ""
	d.record("refused", s.ref(), it.Num+": Claude Code didn't act on the answer")
	for _, msg := range it.views {
		d.showItem(s, it, msg)
	}
	d.pathFails(s, it.Kind, limit, "it doesn't act on answers to "+pathNames[it.Kind]+" from Telegram", "Answer them in the terminal or with 📺 Screen.")
}

// typed judges an attempt to type a prompt. Text the owner has in the prompt
// box, or an open dialog, is no fault of the version.
func (d *Daemon) typed(s *session, err error) {
	var me *drive.MismatchError
	switch {
	case err == nil:
		d.pathWorks(s, pathTyping)
	case errors.As(err, &me) && (me.Sent || !me.Prompt && !s.hasDialog()):
		d.pathFails(s, pathTyping, 2, "text from Telegram can't be typed into it", "Type it in the terminal or with 📺 Screen.")
	}
}

// readTurn looks for a reply and the end of a turn in new transcript lines.
func (d *Daemon) readTurn(s *session, lines [][]byte, events []transcript.Event) {
	if s.Version == "" || d.st.Claude[s.Version][pathTranscript] == works {
		s.stopAt = time.Time{}
		return
	}
	s.heard = s.heard || slices.ContainsFunc(transcript.Entries(lines), func(e transcript.Entry) bool { return e.Kind == transcript.Assistant })
	s.ended = s.ended || slices.ContainsFunc(events, func(e transcript.Event) bool { return e.Kind == transcript.TurnEnd })
	if s.heard && s.ended {
		s.stopAt, s.heard, s.ended = time.Time{}, false, false
		d.pathWorks(s, pathTranscript)
	}
}
