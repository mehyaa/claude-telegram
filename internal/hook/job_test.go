package hook

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBackgroundMoves(t *testing.T) {
	config := filepath.Join(t.TempDir(), "odd [name]")
	dir := filepath.Join(config, "jobs", "new12345")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"sessionId":"new","movedFromSessionId":"old","state":"working"}`), 0o600)
	transcript := func(id string) string { return filepath.Join(config, "projects", "-work-a", id+".jsonl") }

	end := func(sid, job string) bool {
		in := Input{SessionID: sid, TranscriptPath: transcript(sid), Reason: "prompt_input_exit"}
		return one(t, Requests("SessionEnd", in, env(background(job)))).Moving
	}
	if !end("old", "") {
		t.Error("the session that went to the background just ended")
	}
	if !end("new", dir) {
		t.Error("a stopped background session just ended")
	}
	if end("other", "") || end("child", dir) {
		t.Error("another session is moving")
	}

	start := func(sid, job string) (string, string) {
		in := Input{SessionID: sid, TranscriptPath: transcript(sid), Cwd: "/work/a", Source: "fork"}
		s := one(t, Requests("SessionStart", in, env(background(job)))).Session
		return s.Job, s.From
	}
	if job, from := start("new", dir); job != "new12345" || from != "old" {
		t.Errorf("%q from %q", job, from)
	}
	// A claude that a tool of the background session started.
	if job, from := start("child", dir); job != "" || from != "" {
		t.Errorf("%q from %q", job, from)
	}
}

// background is what hooks of a background session get.
func background(job string) map[string]string {
	if job == "" {
		return map[string]string{"CLAUDE_PID": "1", "CLAUDE_CODE_SESSION_ATTENDED": "1"}
	}
	return map[string]string{"CLAUDE_PID": "1", "CLAUDE_CODE_SESSION_ATTENDED": "0", "CLAUDE_CODE_ENTRYPOINT": "cli", "CLAUDE_JOB_DIR": job}
}
