# The phone cannot grant a lasting permission

From the paired chat the owner may allow once, deny with a reason, or approve a plan while keeping manual approval. Allow always, auto mode, and bypass permissions stay on the terminal. Message content passes through Telegram's servers, so a tap there must not change the session's permission mode for good.

## Exception: trusting the folder of a new session

Claude Code asks whether to trust a folder before its first hook runs, and trusting lasts. Without an answer, `/new` in such a folder leads to a session that never starts. So the paired chat may trust a folder, for a session it started with `/new`, when the question on the screen is about that folder or the repository it is in. It takes two taps, and the screen is read again before the key is pressed.
