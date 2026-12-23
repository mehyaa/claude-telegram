# Dialogs are answered by their hook

Claude Code runs the `PermissionRequest` hook beside an open dialog, for questions, permission prompts, and plan approvals. The dialog stays live in the terminal while the hook waits. So `ctg hook PermissionRequest` waits for the owner, and returns the answer from the paired chat as the hook's decision. This replaces keystrokes for dialogs, which ADR 0001 had chosen when only `PreToolUse` had been tried. That hook runs before the dialog appears, so waiting in it hid the dialog.

The first answer wins. Claude Code does not end the hook when the terminal answers, so the daemon ends it once the transcript shows the tool call is over. When the hook or the daemon goes, the dialog is left to the terminal.

A decision holds allow or deny, a reason, and a question's answers. It has no place for a lasting permission (ADR 0003).

## Consequences

- Dialogs are answered in sessions outside tmux, and whatever the dialog looks like. The list of checked Claude Code versions is gone.
- Text the owner sends as a prompt is still typed into the pane (ADR 0001).
- An MCP form is different: it is not drawn while its `Elicitation` hook waits, and Esc then stops the turn. So the hook waits only while the owner is away from the terminal, and ends without an answer when they are back, which draws the form. Outside tmux the owner can't be seen, so it waits 2 minutes. The hook's `statusMessage` says so in the terminal.
- Claude Code passes a hook's answer to a form on without checking it, so ctg checks it against the form's schema.
- All of this rests on behaviour the Claude Code docs do not describe. `probe/hookwait.py` checks it. The daemon also watches the first answers on each new version, and tells the owner once when they have no effect.

## Considered options

- Keep pressing keys. Rejected: every change to a dialog's layout broke it, and none of the dialogs of 2.1.356 were recognised.
