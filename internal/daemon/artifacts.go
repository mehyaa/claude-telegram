package daemon

import (
	"slices"
	"time"

	"github.com/mehyaa/claude-telegram/internal/hook"
	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// artifact is a page the session published on claude.ai.
type artifact struct {
	URL   string    `json:"url"`
	Title string    `json:"title,omitempty"`
	At    time.Time `json:"at"`
}

const (
	keepArtifacts = 20
	showArtifacts = 4 // in the session's view
)

// published notes an artifact, and pings the first time it is published.
func (d *Daemon) published(s *session, a ipc.Artifact, replay bool) {
	if !hook.ArtifactURL(a.URL) {
		return
	}
	i := slices.IndexFunc(s.Artifacts, func(o artifact) bool { return o.URL == a.URL })
	fresh := i < 0
	n := artifact{a.URL, a.Title, d.now()}
	if !fresh {
		if n.Title == "" {
			n.Title = s.Artifacts[i].Title
		}
		s.Artifacts = slices.Delete(s.Artifacts, i, i+1)
	}
	s.Artifacts = append([]artifact{n}, s.Artifacts...) // the newest first
	if len(s.Artifacts) > keepArtifacts {
		s.Artifacts = s.Artifacts[:keepArtifacts]
	}
	if !a.New || !fresh || replay || d.pingsMuted(s) || d.atTerminal(s) {
		return
	}
	text := "🖼 " + s.titled() + " published an artifact"
	if n.Title != "" {
		text += "\n" + d.mask(s, n.Title)
	}
	text += "\n\nIt starts private: your browser must be signed in to the account that published it"
	if f, ok := d.folder(s.Account); ok && s.Account != "" && len(d.folders()) > 1 {
		text += ", 👤 " + d.accountLabel(f)
	}
	d.reply(text+".", keyboard(row(
		telegram.InlineKeyboardButton{Text: "🖼 Open artifact", URL: n.URL},
		openButton(s),
	)))
}

// artifactRows are buttons that open the session's latest artifacts.
func (s *session) artifactRows() (rows [][]telegram.InlineKeyboardButton) {
	for i, a := range s.Artifacts {
		if i == showArtifacts {
			break
		}
		title := a.Title
		if title == "" {
			title = "Artifact"
		}
		rows = append(rows, row(telegram.InlineKeyboardButton{Text: "🖼 " + telegram.Clip(title, 40), URL: a.URL}))
	}
	return rows
}
