// Package ipc is the protocol between the daemon and its local clients
// (`ctg hook`, `ctg pair`): over the daemon's Unix socket, one JSON request
// line and one JSON response line per connection.
//
// When the daemon can't be reached, hooks append their requests to the spool
// file instead (Q29); the daemon replays it on its next start.
package ipc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"time"
)

// Operations.
const (
	OpRegister = "register"       // a session started (SessionStart); Session is set
	OpUpdate   = "session.update" // State, Name and/or Cwd changed
	OpEnd      = "session.end"    // the session ended (SessionEnd)
	OpItemAdd  = "item.add"       // something needs the owner; Item is set
	OpAsk      = "item.ask"       // a dialog opened and its hook waits for the answer; Item is set
	OpFormDone = "form.close"     // a form was answered in the terminal; Item has its server and ID
	OpItemDone = "item.close"     // that something was dealt with; Key and Note
	OpPair     = "pair"           // start pairing; the response has Code
	OpArtifact = "artifact"       // the session published a page; Artifact is set
	OpBlocked  = "blocked"        // auto mode refused an action; Item says which, Note why
	OpSend     = "send"           // push Markdown to the paired chat; Text is set
	OpSendFile = "send.file"      // send the file at Path to the paired chat; Text is its caption
)

// Session states for OpUpdate.
const (
	StateBusy = "busy" // a turn is running
	StateIdle = "idle" // the turn ended
)

// Item kinds (Q3).
const (
	KindPermission = "permission"    // a permission prompt
	KindQuestion   = "question"      // the AskUserQuestion dialog
	KindPlan       = "plan"          // plan approval (ExitPlanMode)
	KindForm       = "form"          // an MCP server's form or link (Elicitation)
	KindPost       = "post_question" // a non-blocking post_question (Q21)
	KindBlock      = "block"         // a ❓ block in the model's reply (Q22)
)

type Request struct {
	Op         string    `json:"op"`
	Time       time.Time `json:"time,omitzero"` // when it happened; set on spooled requests
	SessionID  string    `json:"session_id,omitempty"`
	PID        int       `json:"pid,omitempty"` // instead of SessionID: the session whose process this is (ctg mcp)
	Session    *Session  `json:"session,omitempty"`
	State      string    `json:"state,omitempty"`
	Name       *string   `json:"name,omitempty"`
	Cwd        string    `json:"cwd,omitempty"`
	Prompt     string    `json:"prompt,omitempty"` // OpUpdate: the start of a submitted prompt (Q21)
	Reply      string    `json:"reply,omitempty"`  // OpUpdate at a turn's end: the model's last reply (Q22)
	Tasks      *[]Task   `json:"tasks,omitempty"`  // Stop: background_tasks, replacing the session's list (Q82)
	Crons      *int      `json:"crons,omitempty"`  // Stop: how many session_crons are pending
	Wakes      []Wake    `json:"wakes,omitempty"`  // Stop: what those are
	Artifact   *Artifact `json:"artifact,omitempty"`
	Failure    *Failure  `json:"failure,omitempty"` // StopFailure: the turn ended on an error
	Item       *Item     `json:"item,omitempty"`
	Key        string    `json:"key,omitempty"`
	Note       string    `json:"note,omitempty"`
	Text       string    `json:"text,omitempty"`        // OpSend: Markdown body
	Moving     bool      `json:"moving,omitempty"`      // OpEnd: it starts again elsewhere, as far as is known
	Path       string    `json:"path,omitempty"`        // OpSendFile: absolute
	SessionNum int       `json:"session_num,omitempty"` // OpSend, OpSendFile: optional session number
}

// Wake is a scheduled wake-up from a Stop hook's session_crons.
type Wake struct {
	Schedule  string `json:"schedule"` // a cron expression, in local time
	Recurring bool   `json:"recurring,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
}

// Artifact is a page published on claude.ai.
type Artifact struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
	New   bool   `json:"new,omitempty"` // its first publish, not an update
}

// Failure is why a turn ended without a reply.
type Failure struct {
	Kind    string `json:"kind"`              // rate_limit, server_error, …
	Message string `json:"message,omitempty"` // as shown in the terminal
	Details string `json:"details,omitempty"`
}

// Task is one background task from a Stop hook's background_tasks.
type Task struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // shell, monitor, subagent, workflow, teammate, …
	Description string `json:"description,omitempty"`
	Command     string `json:"command,omitempty"` // a shell's
	Name        string `json:"name,omitempty"`    // a workflow's
}

// Session describes a Claude Code session as its SessionStart hook sees it.
type Session struct {
	ID         string `json:"id"`                    // session_id
	PID        int    `json:"pid,omitempty"`         // CLAUDE_PID
	Cwd        string `json:"cwd"`                   // cwd
	Pane       string `json:"pane,omitempty"`        // TMUX_PANE; empty outside tmux
	TmuxSocket string `json:"tmux_socket,omitempty"` // the first field of $TMUX
	Mailbox    string `json:"mailbox,omitempty"`     // CLAUDE_CODE_MESSAGING_SOCKET
	Transcript string `json:"transcript,omitempty"`  // transcript_path
	Version    string `json:"version,omitempty"`     // Claude Code version
	Name       string `json:"name,omitempty"`        // the session's own name, if any
	Job        string `json:"job,omitempty"`         // what claude attach takes, when it runs in the background
	From       string `json:"from,omitempty"`        // the session that went to the background as this one
}

// Item is something waiting for the owner.
type Item struct {
	Key     string          `json:"key"` // unique within the session: the tool_use_id, or PermKey
	Kind    string          `json:"kind"`
	Tool    string          `json:"tool,omitempty"`   // the tool's name
	Summary string          `json:"summary"`          // one line, e.g. "Bash: make test"
	Detail  json.RawMessage `json:"detail,omitempty"` // the tool's input, for answering from Telegram
	Agent   string          `json:"agent,omitempty"`  // the subagent that asks, if one does
}

// PermKey is a permission prompt's item key. PermissionRequest has no
// tool_use_id, so the key is a hash of the tool and its input, which the
// transcript's tool_use line gives too.
func PermKey(tool string, input json.RawMessage) string {
	var v any
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	canon := []byte(input)
	if dec.Decode(&v) == nil {
		if b, err := json.Marshal(v); err == nil {
			canon = b // maps marshal with sorted keys
		}
	}
	sum := sha256.Sum256(append([]byte(tool+"\x00"), canon...))
	return "perm:" + hex.EncodeToString(sum[:8])
}

type Response struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Number int    `json:"number,omitempty"` // OpRegister: the session's number
	Item   string `json:"item,omitempty"`   // OpItemAdd: the item's number, e.g. "2.1"
	Code   string `json:"code,omitempty"`   // OpPair: the pairing code
	Tag    string `json:"tag,omitempty"`    // OpSend: session tag when one was attached
	As     string `json:"as,omitempty"`     // OpSendFile: "photo", "document", or "asked" when it waits for a tap

	Decision *Decision `json:"decision,omitempty"` // OpAsk: the owner's answer; nil when the dialog closed another way
}

// Decision answers a dialog, in the form a PermissionRequest hook returns it.
// It has no field for a lasting permission: an answer from the paired chat
// can't hold one (ADR 0003).
type Decision struct {
	Behavior     string          `json:"behavior"`               // Allow or Deny
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"` // Allow: the tool's input, with a question's answers
	Message      string          `json:"message,omitempty"`      // Deny: the reason
	Content      json.RawMessage `json:"content,omitempty"`      // Allow, for a form: the values
	Interrupt    bool            `json:"interrupt,omitempty"`    // Deny: stop the turn too, as No does in the terminal
}

const (
	Allow = "allow"
	Deny  = "deny"
)

// Call sends one request to the daemon at socket and waits for the answer,
// within ctx's deadline.
func Call(ctx context.Context, socket string, req Request) (Response, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return Response{}, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return Response{}, err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, err
	}
	if !resp.OK {
		return resp, &DaemonError{resp.Error}
	}
	return resp, nil
}

// Ask reports a dialog and waits, for as long as it takes, until the owner
// answers it or it closes another way. ctx bounds only reaching the daemon.
// The error is about that part: once the daemon has the dialog, losing the
// daemon means there is no answer, and the dialog stays in the terminal.
func Ask(ctx context.Context, socket string, req Request) (*Decision, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(c)
	var got Response
	if err := dec.Decode(&got); err != nil {
		return nil, err
	}
	if !got.OK {
		return nil, &DaemonError{got.Error}
	}
	c.SetDeadline(time.Time{})
	var end Response
	if dec.Decode(&end) != nil {
		return nil, nil
	}
	return end.Decision, nil
}

// DaemonError is an error the daemon sent back, as opposed to not reaching
// it.
type DaemonError struct{ Msg string }

func (e *DaemonError) Error() string { return e.Msg }
