# Hooks that wait beside a dialog

`hookwait.py` checks whether a `PermissionRequest` hook can wait while its
dialog is open, and answer it later. Each case is a real Claude Code session.

```sh
probe/hookwait.py run              # the short cases, about two minutes
probe/hookwait.py run plan-hook    # one of them
probe/hookwait.py long 900 10800   # hold a question, a permission, and a plan open
```

It uses Haiku, its own tmux server, and its own hooks, so an installed ctg
does not see it. Results are added to `.scratch/hookwait/results.jsonl`.

## Claude Code 2.1.356, December 2026

| Case | Result |
|---|---|
| The hook answers a question, a permission, a plan | Works. The dialog is live in the terminal until then. |
| Waits of 15 minutes | Works, for all three. |
| Waits of 3 hours | Works, for all three. |
| A `timeout` of 30 days | Accepted. |
| The terminal answers first | Works. **The hook is not told and keeps running.** |
| The hook is killed, ends without output, or times out | The dialog stays, and the terminal answers it. |
| A subagent's permission and a question at once | Both hooks wait. Either order works. The subagent's hook has its `agent_id`. |
| A session outside tmux | Works. |
| Text that is none of the options | Works. |
| Multi-select | Works, labels joined with `, `. |
| Options with previews | Works. |
| Questions in accept edits, plan, and auto mode | The hook runs and answers. |
| Deny with a `message` | Claude gets the message and carries on. |
| Deny with `interrupt` | The turn stops, as with No in the terminal. |
| A plan approved | Needs `updatedInput`. Lands in manual mode. |
| An MCP form (`Elicitation`) | The hook can answer. **The form is not drawn while the hook waits.** It appears once the hook ends without an answer. |

Not tried: bypass permissions mode. Starting it needs a warning accepted that
Claude Code remembers.
