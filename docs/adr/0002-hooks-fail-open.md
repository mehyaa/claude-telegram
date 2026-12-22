# Hooks fail open

A hook gives up on reaching the daemon after about two seconds, and the session continues terminal-only. After a restart the daemon reports the gap. The bridge must never be what stops a session.

One hook waits longer: `PermissionRequest`, for as long as its dialog is open ([ADR 0007](0007-dialogs-are-answered-by-their-hook.md)). It holds nothing up, because the dialog is live in the terminal meanwhile. When the daemon stops, that hook ends at once without an answer.
