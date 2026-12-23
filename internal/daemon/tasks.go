package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/mehyaa/claude-telegram/internal/telegram"
	"github.com/mehyaa/claude-telegram/internal/transcript"
)

const (
	tasksPage = 5         // tasks on one page of 🧵 Background
	tailLines = 5         // lines of output shown for each
	tailBytes = 256 << 10 // how much of the end of an output file is read
	tailWidth = 160
)

// taskOutput is the file a task's output goes to: the one its start named, or
// the one beside another task's, or where Claude Code puts them.
func (s *session) taskOutput(t bgTask) string {
	if t.Out != "" {
		return t.Out
	}
	if !plainID(t.ID) {
		return ""
	}
	for _, o := range s.Tasks {
		if o.Out != "" && filepath.Base(filepath.Dir(o.Out)) == "tasks" {
			return filepath.Join(filepath.Dir(o.Out), t.ID+".output")
		}
	}
	if s.Transcript == "" {
		return ""
	}
	// ~/.claude/projects/<folder>/<session>.jsonl has its tasks in
	// /tmp/claude-<uid>/<folder>/<session>/tasks.
	folder := filepath.Base(filepath.Dir(s.Transcript))
	id := strings.TrimSuffix(filepath.Base(s.Transcript), ".jsonl")
	return filepath.Join(os.TempDir(), fmt.Sprintf("claude-%d", os.Getuid()), folder, id, "tasks", t.ID+".output")
}

// agentTranscript is where a subagent's transcript is, beside the session's.
func (s *session) agentTranscript(t bgTask) string {
	if t.Kind != "agent" || !plainID(t.ID) || s.Transcript == "" {
		return ""
	}
	return filepath.Join(strings.TrimSuffix(s.Transcript, ".jsonl"), "subagents", "agent-"+t.ID+".jsonl")
}

func plainID(id string) bool {
	return id != "" && !strings.ContainsAny(id, "/\\") && id != "." && id != ".."
}

// lastOutput is the end of a task's output. An agent's output is its
// transcript, so that shows what it last said or did.
func lastOutput(path string) string {
	if path == "" {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return ""
	}
	f, err := os.Open(real)
	if err != nil {
		return ""
	}
	defer f.Close()
	from := max(0, fi.Size()-tailBytes)
	b, err := io.ReadAll(io.NewSectionReader(f, from, tailBytes))
	if err != nil {
		return ""
	}
	if from > 0 {
		if _, rest, ok := strings.Cut(string(b), "\n"); ok {
			b = []byte(rest) // the first line was cut
		}
	}
	if strings.HasSuffix(real, ".jsonl") {
		return cleanTail(transcript.SubagentLast(b))
	}
	return cleanTail(string(b))
}

var ansiRE = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[@-Z\\\\-_])")

// cleanTail keeps the last lines of output as they would look in a terminal:
// no colours, and only the last state of a line that was drawn over.
func cleanTail(text string) string {
	var lines []string
	for l := range strings.SplitSeq(ansiRE.ReplaceAllString(text, ""), "\n") {
		l = strings.TrimRight(l, "\r")
		if i := strings.LastIndexByte(l, '\r'); i >= 0 {
			l = l[i+1:]
		}
		l = strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if unicode.IsControl(r) || r == unicode.ReplacementChar {
				return -1
			}
			return r
		}, l)
		if strings.TrimSpace(l) != "" {
			lines = append(lines, telegram.Clip(strings.TrimRight(l, " "), tailWidth))
		}
	}
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}

// openTasks shows what runs in s's background. The output is read without the
// lock.
func (d *Daemon) openTasks(s *session, page int, msg int64) {
	page = max(0, min(page, (len(s.Tasks)-1)/tasksPage))
	from := page * tasksPage
	shown := append([]bgTask(nil), s.Tasks[min(from, len(s.Tasks)):min(from+tasksPage, len(s.Tasks))]...)
	paths := make([][2]string, len(shown))
	for i, t := range shown {
		paths[i] = [2]string{s.taskOutput(t), s.agentTranscript(t)}
	}
	id := s.ID
	go func() {
		outs := make([]string, len(shown))
		for i, p := range paths {
			if outs[i] = lastOutput(p[0]); outs[i] == "" {
				outs[i] = lastOutput(p[1])
			}
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if s := d.byID(id); s != nil {
			d.editMode(msg, d.tasksView(s, page, shown, outs), "HTML")
		}
	}()
}

func (d *Daemon) tasksView(s *session, page int, shown []bgTask, outs []string) view {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n🧵 <b>%s</b> · in the background · %s\n", htmlEscape(d.header()), htmlEscape(s.ref()), d.now().Local().Format("15:04:05"))
	if len(shown) == 0 {
		b.WriteString("\nNothing is running.")
	}
	for i, t := range shown {
		icon, noun := "🧵", "task"
		for _, k := range taskKinds {
			if k.id == t.Kind {
				icon, noun = k.icon, k.noun
			}
		}
		desc := telegram.Clip(d.mask(s, t.Desc), 120)
		if desc == "" {
			desc = noun
		}
		fmt.Fprintf(&b, "\n%s <b>%s</b>", icon, htmlEscape(desc))
		if !t.Since.IsZero() {
			fmt.Fprintf(&b, " · %s", runningFor(d.now().Sub(t.Since)))
		}
		b.WriteString("\n")
		if out := d.mask(s, outs[i]); out != "" {
			fmt.Fprintf(&b, "<pre>%s</pre>", htmlEscape(out))
		} else {
			b.WriteString("<i>no output to show</i>\n")
		}
	}
	if len(shown) > 0 && s.Pane != "" {
		b.WriteString("\nTo stop one, use /tasks on 📺 Screen.")
	}
	at := func(p int) string { return fmt.Sprintf("bg:%s:%d", s.scope(), p) }
	r := row(button("↻ Refresh", at(page)))
	if page > 0 {
		r = append(r, button("‹ Newer", at(page-1)))
	}
	if (page+1)*tasksPage < len(s.Tasks) {
		r = append(r, button("More ›", at(page+1)))
	}
	rows := row(button("« "+s.ref(), "s:"+s.scope()))
	if ok, _ := canKeys(s); ok && len(shown) > 0 {
		rows = append(rows, button("📺 Screen", "sc:"+s.scope()))
	}
	return view{b.String(), keyboard(r, rows)}
}

func runningFor(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	}
	return shortDuration(d)
}
