package daemon

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/transcript"
)

// watchLoop reads the sessions' transcripts. Only the transcript says when
// a dialog was cancelled, a permission denied or a turn cut short by Esc:
// no hook runs for those (step 1, unknowns 5 and 6).
func (d *Daemon) watchLoop(ctx context.Context) {
	t := time.NewTicker(d.cfg.WatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.watch()
			d.watchStarting()
		}
	}
}

func (d *Daemon) watch() {
	type job struct {
		s    *session
		tail *transcript.Tail
		path string
		subs time.Time // when set, look for ends in the subagents' transcripts written since
	}
	var jobs []job
	d.mu.Lock()
	for _, s := range d.st.Sessions {
		if s.Transcript == "" {
			continue
		}
		foreign := s.foreignSince()
		if s.tail == nil {
			if s.ReadTo > 0 {
				// After a restart, carry on where the last run stopped.
				s.tail = transcript.NewTailAt(s.Transcript, s.ReadTo)
			} else {
				// History is skipped: what matters is what happens from now.
				s.tail = transcript.NewTail(s.Transcript, true)
			}
		}
		if foreign.IsZero() {
			s.subs = nil
		} else if d.now().Sub(s.subsAt) < d.cfg.SubsEvery {
			foreign = time.Time{}
		} else {
			s.subsAt = d.now()
		}
		jobs = append(jobs, job{s, s.tail, s.Transcript, foreign})
	}
	d.mu.Unlock()

	// The files are read without the lock; only this goroutine uses tails.
	for _, j := range jobs {
		lines, err := j.tail.PollLines()
		if err != nil {
			d.cfg.Log.Warn("reading a transcript", "session", j.s.Num, "err", err)
			continue
		}
		var events []transcript.Event
		var results []agentResult
		for _, l := range lines {
			events = append(events, transcript.Parse(l)...)
		}
		if !j.subs.IsZero() {
			ends, done := d.subagentEnds(j.s, j.path, j.subs)
			events, results = append(events, ends...), done
		}
		d.mu.Lock()
		if d.byID(j.s.ID) == j.s {
			moved := j.s.ReadTo != j.tail.Offset()
			j.s.ReadTo = j.tail.Offset()
			for _, r := range results {
				d.toolEnded(j.s, r.agent, r.use, r.event)
			}
			d.apply(j.s, events)
			d.readTurn(j.s, lines, events)
			d.worksAgain(j.s, lines, events)
			d.feedFollow(j.s, lines)
			if moved || len(events) > 0 || len(results) > 0 {
				d.save()
			}
		}
		d.mu.Unlock()
	}
	d.mu.Lock()
	d.flushFollow(false)
	d.mu.Unlock()
}

// foreignSince is since when something is open that ends in a subagent's
// transcript: a task one started, or a dialog one is waiting on. It is zero
// when there is nothing.
func (s *session) foreignSince() time.Time {
	var first time.Time
	note := func(t time.Time) {
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	for _, t := range s.Tasks {
		if !t.Own {
			note(t.Since)
		}
	}
	for _, it := range s.Items {
		if it.Agent != "" {
			note(it.Added)
		}
	}
	return first
}

// subTail follows one subagent's transcript.
type subTail struct {
	tail *transcript.Tail
	uses map[string]toolUse
}

// toolUse is what is kept of a tool call, to know its dialog by.
type toolUse struct{ name, key, brief string }

func useOf(e transcript.Event) toolUse {
	return toolUse{e.ToolName, ipc.PermKey(e.ToolName, e.Input), brief(e.Input)}
}

// brief is what a call is about, for when a dialog's input isn't quite the
// model's: the command, or the name of the file.
func brief(input json.RawMessage) string {
	for _, f := range []string{"command", "file_path", "notebook_path", "url"} {
		if v := detailString(input, f); v != "" {
			if strings.HasSuffix(f, "_path") {
				v = filepath.Base(v)
			}
			return v
		}
	}
	return ""
}

// agentResult is a tool call of a subagent that finished.
type agentResult struct {
	agent string
	use   toolUse
	event transcript.Event
}

// subagentEnds reads what the session's subagents wrote and returns the
// tasks and the tool calls that ended. Files untouched since shortly before
// since are skipped: they can't say how something ended that was open then.
// It runs without the lock, like the reading of transcripts.
func (d *Daemon) subagentEnds(s *session, path string, since time.Time) (events []transcript.Event, results []agentResult) {
	if s.subs == nil {
		s.subs = map[string]*subTail{}
	}
	filepath.WalkDir(strings.TrimSuffix(path, ".jsonl")+"/subagents", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		sub := s.subs[p]
		if sub == nil {
			if fi, err := e.Info(); err != nil || fi.ModTime().Before(since.Add(-time.Minute)) {
				return nil
			}
			sub = &subTail{transcript.NewTail(p, false), map[string]toolUse{}}
			s.subs[p] = sub
		}
		lines, err := sub.tail.PollLines()
		if err != nil {
			d.cfg.Log.Warn("reading a subagent's transcript", "session", s.Num, "err", err)
			return nil
		}
		agent := strings.TrimPrefix(strings.TrimSuffix(filepath.Base(p), ".jsonl"), "agent-")
		for _, l := range lines {
			for _, e := range transcript.ParseSubagent(l) {
				switch e.Kind {
				case transcript.ToolUse:
					sub.uses[e.ToolID] = useOf(e)
				case transcript.ToolResult:
					results = append(results, agentResult{agent, sub.uses[e.ToolID], e})
					delete(sub.uses, e.ToolID)
				case transcript.SubagentTaskEnd:
					events = append(events, e)
				}
			}
		}
		return nil
	})
	return events, results
}

const keepTools = 200

// isDialog reports whether an item is a dialog on the screen, which can't
// outlive its turn.
func isDialog(it *item) bool {
	return it.Kind == ipc.KindQuestion || it.Kind == ipc.KindPermission || it.Kind == ipc.KindPlan
}

func (d *Daemon) apply(s *session, events []transcript.Event) {
	for _, e := range events {
		switch e.Kind {
		case transcript.ToolUse:
			if s.toolUses == nil || len(s.toolUses) > keepTools {
				s.toolUses, s.toolDescs = map[string]toolUse{}, map[string]string{}
			}
			s.toolDescs[e.ToolID] = detailString(e.Input, "description")
			s.toolUses[e.ToolID] = useOf(e)
			if e.StopID != "" {
				if s.stopIDs == nil {
					s.stopIDs = map[string]string{}
				}
				s.stopIDs[e.ToolID] = e.StopID
			}
		case transcript.ToolResult:
			d.toolEnded(s, "", s.toolUses[e.ToolID], e)
			if e.StartID != "" {
				kind := e.StartKind
				if s.toolUses[e.ToolID].name == "Monitor" {
					kind = "monitor"
				}
				d.startTask(s, e.StartID, kind, s.toolDescs[e.ToolID], e.Output)
			}
			if id := s.stopIDs[e.ToolID]; id != "" {
				delete(s.stopIDs, e.ToolID)
				if !e.IsError {
					d.endTask(s, id, false)
				}
			}
		case transcript.TaskEnd:
			d.endTask(s, e.EndedID, true)
		case transcript.SubagentTaskEnd:
			d.endTask(s, e.EndedID, false)
		case transcript.Interrupted:
			d.closeDialogs(s, "interrupted")
			s.Busy = false
			s.wokeAt = time.Time{}
			s.Ran = true
		case transcript.TurnEnd:
			d.closeDialogs(s, "closed")
			s.Busy = false
			s.wokeAt = time.Time{}
			s.Ran = true
		}
	}
	d.noteIdle(s, false)
}

// toolEnded closes the dialog of a tool call that has finished, one way or
// the other. agent is the subagent that made the call, if one did: other
// calls go on while its dialog is open, so only its own may close it.
func (d *Daemon) toolEnded(s *session, agent string, use toolUse, e transcript.Event) {
	find := func(same func(*item) bool) int {
		same2 := func(it *item) bool { return isDialog(it) && it.Agent == agent && same(it) }
		// Of two equal calls, the answered one is the one that finished.
		if i := slices.IndexFunc(s.Items, func(it *item) bool { return it.decided && same2(it) }); i >= 0 {
			return i
		}
		return slices.IndexFunc(s.Items, same2)
	}
	i := find(func(it *item) bool { return it.Key == e.ToolID || use.key != "" && it.baseKey() == use.key })
	if i < 0 && use.name != "" {
		// The dialog's input may differ from the model's, say a path made
		// absolute.
		i = find(func(it *item) bool {
			return it.Kind == ipc.KindPermission && it.Tool == use.name && brief(it.Detail) == use.brief
		})
	}
	if i < 0 {
		return
	}
	it := s.Items[i]
	var note string
	switch {
	case it.Kind == ipc.KindQuestion && e.IsError:
		note = "cancelled"
	case it.Kind == ipc.KindQuestion:
		note = "answered"
		if len(e.Answers) > 0 {
			note += ": " + answersText(it, e.Answers)
		}
	case it.Kind == ipc.KindPlan && e.IsError:
		note = "sent back"
	case it.Kind == ipc.KindPlan:
		note = "approved"
	case e.IsError:
		note = "denied"
	default:
		note = "allowed"
	}
	d.closeAt(s, i, note)
}

func answersText(it *item, answers map[string]string) string {
	var parts []string
	for _, q := range parseAsk(it.Detail).Questions {
		if a, ok := answers[q.Question]; ok {
			parts = append(parts, q.Question+" → "+a)
		}
	}
	return strings.Join(parts, "; ")
}

// closeDialogs closes the session's open dialogs: none survives its turn,
// but for those of subagents that carry on in the background.
func (d *Daemon) closeDialogs(s *session, note string) {
	d.closeForms(s, note)
	for i := len(s.Items) - 1; i >= 0; i-- {
		it := s.Items[i]
		if isDialog(it) && !s.hasTask(it.Agent) {
			d.closeAt(s, i, note)
		}
	}
}

var (
	// "[answer to 2.3] …" is how Telegram types a post_question answer (Q21).
	answerToRE = regexp.MustCompile(`^\[answer to (\d+\.\d+)\]\s*(.*)`)
	// "2.3 b" is how the owner answers one in the terminal.
	itemNumRE = regexp.MustCompile(`^(\d+\.\d+)(?:[\s:.,)]+(.*)|$)`)
)

// promptSeen closes the non-blocking question a prompt answers (Q21). A
// prompt that names none leaves them open.
func (d *Daemon) promptSeen(s *session, prompt string) {
	prompt = strings.TrimSpace(prompt)
	num, rest, by := "", "", ""
	if m := answerToRE.FindStringSubmatch(prompt); m != nil {
		num, rest, by = m[1], m[2], "telegram"
	} else if m := itemNumRE.FindStringSubmatch(prompt); m != nil {
		num, rest = m[1], m[2]
	} else {
		return
	}
	i := slices.IndexFunc(s.Items, func(it *item) bool { return it.Num == num && isQuestion(it) })
	if i < 0 {
		return
	}
	if by != "" {
		s.Items[i].AnsweredBy = by
	}
	note := "answered"
	if rest = oneLine(rest); rest != "" {
		note += ": " + rest
	}
	d.closeAt(s, i, note)
	d.refreshStatus(s)
}
