package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
	"github.com/mehyaa/claude-telegram/internal/transcript"
)

// failed is a turn that ended on an error, until the session works again.
type failed struct {
	Title string    `json:"title"`
	At    time.Time `json:"at"`
	Told  bool      `json:"told,omitempty"`
}

const (
	failWindow  = 10 * time.Minute // sessions that fail alike in this time share a ping
	limitWindow = 6 * time.Hour    // the same for a usage limit, whose text says when it ends
	againWindow = 5 * time.Minute
)

// failTitle names what StopFailure's error means for the owner.
func failTitle(kind string) string {
	switch kind {
	case "rate_limit":
		return "⛔ Usage limit reached"
	case "authentication_failed":
		return "🔑 Sign-in needed"
	case "oauth_org_not_allowed":
		return "🔑 The organization doesn't allow this sign-in"
	case "cloud_credential_error":
		return "🔑 Cloud sign-in needed"
	case "account_on_hold":
		return "⛔ The account is on hold"
	case "billing_error":
		return "💳 Billing problem"
	case "invalid_request":
		return "⚠️ The API refused the request"
	case "model_not_found":
		return "⚠️ The model isn't available"
	case "server_error":
		return "⚠️ The API failed or can't be reached"
	case "max_output_tokens":
		return "⚠️ The reply was cut off: too long"
	case "", "unknown":
		return "⚠️ The turn ended on an error"
	}
	return "⚠️ The turn ended on an error: " + telegram.Clip(strings.ReplaceAll(kind, "_", " "), 60)
}

// turnFailed notes that s's turn ended on an error, and pings. Idle pings can
// be off; a mute covers this too.
func (d *Daemon) turnFailed(s *session, f ipc.Failure, replay bool) {
	title := failTitle(f.Kind)
	why := oneLine(strings.TrimPrefix(strings.TrimSpace(f.Message), "API Error: "))
	if why == "" {
		why = oneLine(f.Details)
	}
	why = telegram.Clip(d.mask(s, why), 300)
	s.Failed = &failed{Title: title, At: d.now()}
	d.record("failed", s.ref(), strings.TrimSpace(f.Kind+" "+why))
	if replay || d.pingsMuted(s) || d.atTerminal(s) {
		return
	}
	s.Failed.Told = true
	head := title
	if a, ok := d.folder(s.Account); ok && s.Account != "" && len(d.folders()) > 1 {
		head += " · 👤 " + d.accountLabel(a)
	}
	if why != "" {
		head += "\n" + why
	}
	key, window := "failed "+head, failWindow
	switch f.Kind {
	case "rate_limit":
		window = limitWindow
	case "server_error":
		key = "failed " + title // one outage has many error texts
	}
	if s.TurnFrom == "telegram" {
		// Whoever just sent this needs to hear that it failed again.
		d.st.Bundles = slices.DeleteFunc(d.st.Bundles, func(b *bundle) bool { return b.Key == key && slices.Contains(b.Lines, s.titled()) })
	}
	d.tellBundled(s, key, head, s.titled(), window)
}

// worksAgain looks in new transcript lines for a reply after s's turn failed,
// and says so: after a usage limit Claude Code can go on by itself, and no hook
// tells of it. The owner isn't told of a turn they just started themselves.
func (d *Daemon) worksAgain(s *session, lines [][]byte, events []transcript.Event) {
	f := s.Failed
	if f == nil || !slices.ContainsFunc(lines, func(l []byte) bool {
		at, ok := transcript.ReplyAt(l)
		return ok && at.After(f.At)
	}) {
		return
	}
	s.Failed = nil
	if !slices.ContainsFunc(events, func(e transcript.Event) bool {
		return e.Kind == transcript.TurnEnd || e.Kind == transcript.Interrupted
	}) {
		s.Busy = true
		d.noteIdle(s, false)
	}
	if !f.Told || d.pingsMuted(s) || d.atTerminal(s) {
		return
	}
	d.tellBundled(s, "again", "▶️ Working again", fmt.Sprintf("%s, after %s", s.titled(), shortDuration(d.now().Sub(f.At))), againWindow)
}

// blocked tells of an action that auto mode refused. It opens no dialog, and
// it can't be allowed from the paired chat (ADR 0003).
func (d *Daemon) blocked(s *session, what, reason string, agent bool) {
	if !d.blocksOn() || d.pingsMuted(s) || d.atTerminal(s) {
		return
	}
	line := "• " + telegram.Clip(d.mask(s, oneLine(what)), 200)
	if agent {
		line += " (subagent)"
	}
	if reason = oneLine(d.mask(s, reason)); reason != "" {
		line += "\n   " + telegram.Clip(reason, 300)
	}
	d.tellBundled(s, "blocked "+s.ID, "🚧 "+s.titled()+" · auto mode blocked", line, blockedWindow)
}

const blockedWindow = 5 * time.Minute

func (d *Daemon) blocksOn() bool { return d.st.Prefs.Blocks == nil || *d.st.Prefs.Blocks }
