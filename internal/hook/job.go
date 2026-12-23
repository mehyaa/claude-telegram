package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
)

// job is what Claude Code keeps of a background session, in
// <config folder>/jobs/<id>/state.json.
type job struct {
	SessionID string `json:"sessionId"`
	From      string `json:"movedFromSessionId"` // the session that went to the background as this one
}

var jobIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func readJob(dir string) (j job) {
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		json.Unmarshal(b, &j)
	}
	return j
}

// jobOf returns the ID that `claude attach` takes when session sid runs in
// the background, and the session it was before that. dir is CLAUDE_JOB_DIR; a
// claude started by a background session's tools inherits it, and is not that
// job.
func jobOf(dir, sid string) (id, from string) {
	if dir == "" {
		return "", ""
	}
	j := readJob(dir)
	if id = filepath.Base(dir); j.SessionID != sid || !jobIDRE.MatchString(id) {
		return "", ""
	}
	return id, j.From
}

// wentToBackground reports whether a background session took over from sid,
// whose transcript is <config folder>/projects/<folder>/<sid>.jsonl.
func wentToBackground(transcript, sid string) bool {
	if transcript == "" || sid == "" {
		return false
	}
	config := filepath.Dir(filepath.Dir(filepath.Dir(transcript)))
	states, _ := filepath.Glob(filepath.Join(globEscape(config), "jobs", "*", "state.json"))
	for _, p := range states {
		if readJob(filepath.Dir(p)).From == sid {
			return true
		}
	}
	return false
}

var globRE = regexp.MustCompile(`[\\*?\[]`)

func globEscape(p string) string { return globRE.ReplaceAllString(p, `\$0`) }
