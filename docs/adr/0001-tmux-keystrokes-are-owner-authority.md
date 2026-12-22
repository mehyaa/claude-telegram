# Owner authority is keystrokes in the session's terminal

The bridge acts as the owner. Claude Code treats a mailbox message as a peer message: it carries no user authority and is never approval. A prompt from the owner is typed into the session's tmux pane, and only when the screen shows an empty prompt box. A session with no pane is read-only for prompts and is reached only through the mailbox.

Dialogs were answered by keystrokes too. [ADR 0007](0007-dialogs-are-answered-by-their-hook.md) replaced that part.

## Considered options

- Post to the messaging socket. Rejected: the model is told the message is not the user.
