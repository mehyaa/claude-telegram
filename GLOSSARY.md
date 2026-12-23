# Claude Telegram

The bridge between the Claude Code sessions on this workstation and one paired Telegram chat. The terminal and the phone stay live together, and whichever side answers first is the owner.

## Language

**Session**:
An interactive Claude Code conversation registered with the bridge. It keeps one number until it ends, also when it moves to the background and back.
_Avoid_: Chat, thread

**Read-only session**:
A session with no tmux pane. It can be listed and reached through the mailbox, and it cannot be typed into.
_Avoid_: Headless session, editor session

**Background session**:
A read-only session that Claude Code runs without a terminal, after `/bg` or from `claude agents`. It is the same session as before the move, with the same number, although Claude Code gives it a new ID.
_Avoid_: Job, detached session, background task

**Mailbox**:
The cross-session channel. A message on it is a peer message and is not the owner.
_Avoid_: Socket, bridge note

**Owner**:
The person who can approve and instruct a session, at its terminal or from the paired chat.
_Avoid_: User, admin

**Config folder**:
A folder where Claude Code keeps one account's settings, sign-in, and history: `~/.claude`, or the one `CLAUDE_CONFIG_DIR` names. An owner can have several, and they can share parts through symlinks.
_Avoid_: Profile, workspace

**Account**:
What a session is started as: a config folder, with the provider switch its sessions run with, such as Bedrock. It has a short label the owner can change.
_Avoid_: Login, user

**Paired chat**:
The single Telegram chat the bridge accepts.
_Avoid_: Allowlist, login

**Pending item**:
An open ask from a session: a dialog, a form, a posted question, or a closing question. A dialog or a form closes with its turn. A question stays open until it is answered or dismissed, or its session ends.
_Avoid_: Notification, alert

**Dialog**:
A question, permission prompt, or plan approval drawn in the terminal.
_Avoid_: Modal, popup

**Posted question**:
A question the model asks through the bridge without stopping its turn.
_Avoid_: Async question

**Closing question**:
A question written in the model's reply, which becomes a pending item when the turn ends.
_Avoid_: Inline question, question block

**Follow**:
A subscription that streams a session's new messages to the paired chat. Several sessions can be followed at once.
_Avoid_: Watch, tail

**Form**:
What an MCP server asks the owner to fill in, or the link it wants opened. It is either on the phone or in the terminal, never both.
_Avoid_: Elicitation, survey

**Mute**:
A silence on pings, for every session or for one. Pending items are still recorded.
_Avoid_: Snooze

**Remote keyboard**:
The paired chat's view of a session's screen, and the keys sent to that screen.
_Avoid_: Screen share, remote control

**Background work**:
A shell, monitor, agent, workflow, teammate, cloud session, or MCP task that keeps running after the turn that started it. All but shells and monitors come back to the session when they are done.
_Avoid_: Job, task

**Idle**:
A session whose turn has ended, with no dialog open and no background work that will come back to it. It can still have questions open. With a shell or a monitor running it counts as idle after 5 quiet minutes.
_Avoid_: Done, finished

**Answer in the terminal**:
The outcome when the bridge can no longer pass on an answer to a dialog, because its hook ended or the bridge started after it opened.
_Avoid_: Failed answer, mismatch
