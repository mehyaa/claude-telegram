# Claude Telegram Bot

Two-way control of local Claude Code sessions from Telegram: read and follow
sessions, answer their questions and permission prompts, and send them
messages, while the terminal stays live.

The terminal and the phone stay live together, and whichever side answers
first wins. The sections under **Using it** are the features. Vocabulary is
in [`GLOSSARY.md`](GLOSSARY.md). Decisions that are hard to undo are in
[`docs/adr/`](docs/adr/). Released under the [MIT license](LICENSE).

## Requirements

### To run

- Linux, amd64 or arm64, with a systemd user session (`systemctl --user`).
  The service step installs and starts `ctg` there.
- A Telegram account, and a bot token from
  [@BotFather](https://t.me/BotFather).
- Claude Code, as `claude` on `PATH`. The mcp step calls it.
- tmux. The bot types into a session through it. Dialogs are answered
  without it.
- bash. The shell step sources the tmux wrapper from `~/.bashrc`.
- Outbound HTTPS to `api.telegram.org`.

### To develop

- Go 1.26 or later, the version in `go.mod`.
- tmux. The typing tests and `scripts/test-claude-tmux.sh` start a tmux
  server of their own. A missing tmux skips those tests.
- bash.
- shellcheck. CI runs it on `scripts/*.sh`, `probe/*.sh`, and
  `contrib/*.bash`.
- jq, for the shell scripts in `probe/`.

## Setup

1. Create a bot with [@BotFather](https://t.me/BotFather).
2. Put its token in `.env` in this repo (it's gitignored):

   ```dotenv
   TELEGRAM_BOT_TOKEN=123456:ABC...
   TELEGRAM_BOT_NAME=my_ctg_bot
   TELEGRAM_USER_ID=12345678
   ```

   The name and user ID are optional: the pairing step names the bot to open,
   and checks the paired chat against your user ID. Without a `.env`, the
   token step asks for the token instead. `ctg install` reads `.env` from the
   current directory, or `$CTG_ENV_FILE`.
3. Get a `ctg` binary and run the installer. From a [GitHub
   release](https://github.com/mehyaa/claude-telegram/releases/latest),
   download `ctg-linux-amd64` or `ctg-linux-arm64`. There is no `curl | sh`:

   ```sh
   chmod +x ctg-linux-amd64
   ./ctg-linux-amd64 install
   ```

   From this repo instead: `go build -o ctg ./cmd/ctg && ./ctg install`.

   The installer goes through every step, asking before each. The `binary`
   step copies **this** executable to `~/.local/bin/ctg`; everything else
   runs that copy, not the file you started from.

   | Step | What it does |
   |---|---|
   | `binary` | copies this executable to `~/.local/bin/ctg` |
   | `token` | stores the token in `~/.config/claude-telegram/token`, mode 0600, without printing it, and offers to make `.env` 0600 |
   | `pair` | shows a 6-digit code to send to the bot from your Telegram account, waits for it, and checks the paired chat against `TELEGRAM_USER_ID` |
   | `service` | installs and starts the systemd user service `ctg` |
   | `hooks` | backs up Claude Code's `settings.json` and adds ctg's hooks; other hooks stay |
   | `mcp` | adds the ctg MCP server (`post_question`, `send_message`, `send_file`) for all projects |
   | `shell` | copies the tmux wrapper to `~/.local/share/claude-telegram/` and sources it from `~/.bashrc` |

   The `hooks` and `mcp` steps cover every Claude Code config folder:
   `~/.claude`, each `~/.claude-*` that has a `.claude.json`, and
   `CLAUDE_CONFIG_DIR` when it is set. A settings file that several folders
   share through a symlink is changed once, and the symlink stays. After
   adding an account, run `ctg install hooks mcp` again. `/status` names a
   folder that is missing something.

   One step at a time: `ctg install pair`. `--yes` skips the questions.
   Every step can be run again: after `git pull`, `go build -o ctg ./cmd/ctg`
   and `./ctg install --yes binary service` puts the new build in place.

Turn on two-step verification for the Telegram account you pair: whoever holds
it controls your sessions. Claude Code sessions join when they start, so
restart the ones already running. To pair a different chat later, run
`ctg install pair` and send the code from that chat.

`ctg uninstall` undoes the steps, last first, asking before each: shell, mcp,
hooks, service, config, binary. `--yes` answers yes, including deleting the
token, the paired chat and the audit log.

With the `shell` step, `claude` in a terminal starts in a tmux session of its
own, `claude-<folder>`, so the bot can type into it. `claude <name>`, with one
word as the only argument, names the session instead: it attaches to tmux
session `claude-<name>` if there is one, from any folder, and otherwise starts
`claude --name <name>` there, in a window called `<name>: ~/folder`. Inside
tmux it switches to that session. Words that aren't lowercase kebab-case or
snake_case are converted (`MyApp` → `my-app`); a quoted prompt such as
`claude "fix the bug"` still starts a session with that prompt.

## Commands

| Command | What it does |
|---|---|
| `ctg daemon` | run the Telegram bot (the systemd user service runs this) |
| `ctg pair` | print a new pairing code; the running daemon accepts it for 15 minutes |
| `ctg send [--session N] [text]` | send a Markdown message to the paired chat (stdin if no text / lone `-`) |
| `ctg send [--session N] --file <path> [caption]` | send a file to the paired chat |
| `ctg hook <event>` | called by Claude Code's hooks; reads the hook input on stdin |
| `ctg mcp` | the MCP server (`post_question`, `send_message`, `send_file`), run by Claude Code |
| `ctg install [--yes] [step…]` | install, asking before each step |
| `ctg uninstall [--yes] [step…]` | undo the install, last first |
| `ctg update` | download the latest signed release for this CPU, check `SHA256SUMS` and its ed25519 signature, replace `~/.local/bin/ctg`, re-run hooks/service/shell if those embedded files changed, restart the service |
| `ctg keygen [file]` | generate an ed25519 key pair for signing releases; writes the private key (mode 0600) and prints the public hex to compile in |
| `ctg sign <SHA256SUMS> <key>` | write `SHA256SUMS.sig` (the release workflow) |
| `ctg verify <SHA256SUMS>` | check `SHA256SUMS.sig` with the key compiled into this binary (the release workflow) |
| `ctg version` | print the version |
| `ctg help` | list commands |

`ctg update` refuses a release whose signature doesn't verify with the public
key compiled into the ctg that runs it. v1.1.0 and older have no key, so they
can't update themselves: install the next version by hand once, with
`ctg install binary` from the new binary, then restart the service.

Tag `v*` (for example `v0.3.1`) to make a release. The workflow builds
`linux/amd64` and `linux/arm64`, stamps `ctg version`, signs `SHA256SUMS` with
the GitHub Actions secret `CTG_RELEASE_KEY`, and stops if the compiled-in key
doesn't verify the signature. A new key ships inside a release signed with the
old one. A fork makes its own with `ctg keygen`: the public hex goes in
`internal/update/pubkey.go`, the private hex in the secret.

## Using it

Every command is in the Telegram menu. Typed commands and buttons do the
same thing. The list and the session menu keep the common actions on the
message and put the rest behind ⋯, editing that message in place. There is
no reply keyboard: those taps would be typed into the session as text.

### Sessions

`/list` shows every interactive session. One joins when it starts and keeps
a number until it ends. Items under it are numbered `2.1`, `2.2`. Tap a row
to select it. The label is the session's own name, otherwise its folder and
branch.

| | |
|---|---|
| ⚙️ working | a turn is running |
| ❓ waiting | a dialog is open |
| 🐚 shell | a background shell is still running |
| 📡 monitor | a background monitor is still running |
| 🤖 agent | a background agent is still running |
| 🕸 👥 ☁️ 🔌 🧵 | a workflow, a teammate, a cloud session, an MCP task, or another kind of background work is still running |
| ⏳ starting | started from Telegram, and not checked in yet |
| ⛔ stopped | the last turn ended on an error, such as a usage limit |
| 💤 idle | the turn has ended, and no background work will come back to the session |
| 💤⏰ | idle, and the session will wake itself |

The background icons also sit beside ⚙️ during a turn, and they combine when
more than one kind is left. The session view counts the active ones on their own
line. `/legend` lists every icon.

🧵 Background, in the session view, lists what runs there: its kind, what it is
for, how long it has run, and the last lines of its output. For an agent that is
what it last said or did. It changes nothing; to stop a task, use `/tasks` on
📺 Screen. A session that will wake itself shows when, whether that repeats, and
the start of the prompt.

A session that is not in tmux is read-only. Text and files still reach it,
through Claude Code's mailbox, as a message that is not you: it carries no
authority and is never an approval.

A session that runs in the background, after `/bg` or from `claude agents`, is
marked 🌙 and works like a read-only one. Its dialogs can still be answered from
Telegram. It keeps its number, open questions, mute, and follow when it moves to
the background and when you bring it back within a minute. A session you resume
within a day gets its old number back if that is free. The session view shows
the `claude attach` command that opens it.

### Pings

A one-line ping arrives when a session needs you. Everything else waits
until you ask for it.

A session pings once when it becomes idle, including a turn that was waiting
on background work. It says how many questions are waiting. Agents,
workflows, and other work that reports back hold the ping until it has. A
shell or a monitor may never end, so with only those left the session pings
after 5 quiet minutes and names what is still running. That ping is
skipped when you typed the turn at the terminal and that tmux client was
used in the last minute, and when a question was sent in the last minute. A
session that will wake itself gets that first ping and no reminders.

Reminders are off until `/settings` turns them on. A session's ⋯ menu can
override that with ⏰ Reminders, and idle pings with 💤 Pings. Once on, they
fire at 5 minutes, 10, 15, 30, 1 hour, 2, 4, 8, 12, and 16 hours, then one last
notice that reminders have stopped. They cover an idle session, and one that
waits for an answer: a dialog, or a question posted while it works. A session
gets one reminder at a time, with what is waiting. The schedule starts over
when the session runs again, asks something new, or you open it. A step that
passes during a mute is not made up for.

When a turn ends on an error, the ping says which: a usage limit, a sign-in, a
billing problem, or the API failing. The session shows ⛔ until it works again,
and a second ping says when it went on by itself, as Claude Code can do after a
usage limit. Sessions that hit the same limit share one ping, which grows
silently. Turning idle pings off does not stop these; a mute does.

The first time a session publishes an artifact, a ping brings its title and a
button that opens it. Updates are silent. An artifact starts private, so the
browser on the phone must be signed in to the account that published it. The
session view keeps buttons for the latest ones.

In auto mode a blocked action opens no dialog, so a ping says what was blocked
and why. Blocks within 5 minutes share one message. It has no button to allow
the action: auto mode stays on the terminal. Auto mode blocks in `/settings`
turns these pings off.

A message Telegram doesn't take is sent again: when the connection is back,
or after the wait Telegram asks for. Messages stay in order. During a backlog
followed messages wait, and the oldest are skipped, so pings get through.

`/mute [n] [30m|2h|1d]` silences pings for every session or for one, idle
pings and reminders included. With no duration it lasts until `/unmute`.
Plain `/unmute` ends every mute. Muted items still show in `/pending`. The
header shows 🔕 while any mute is on.

A ping also arrives when the machine is in trouble; see [Host](#host).

### Answering

`/pending [n]` lists what is waiting, for every session or for one. Six
kinds of item ping you:

- a question dialog, including multi-select and a free-text Other
- a permission prompt
- a plan approval
- a form an MCP server asks you to fill in, or a link it wants opened
- a posted question, which returns at once so the model keeps working
- a closing question: a ❓ block in the model's reply, with its ➡️ recommendation

A dialog stays open on the terminal, and its hook waits beside it for the
phone. Whichever side answers first wins, and the phone says who did. This
works on any Claude Code version, and for a session outside tmux.

From the phone you can Allow once, or Deny. Deny stops the turn, as No does in
the terminal. With a reason Claude carries on, and is told why. On a plan you can
Approve, keeping manual approval, or send it back with Change. Allow always,
and approving a plan into auto mode, stay on the terminal. A tap here does
not change the session's permission mode for good.

Several questions are collected, then sent in one go.

An item says to answer in the terminal when its hook is no longer there: ctg
was restarted while the dialog was open, or it opened before ctg ran. 📺
Screen can still answer it.

A form comes with buttons for its choices and ✍️ for text and numbers. Each value
is checked against the form's rules, and 📤 Send returns them all; 🚫 Decline
refuses. A link shows its full address and a button that opens it. One that leads
or returns to `localhost` only works on the workstation, and says so. Claude Code
shows either ctg or the terminal a form, not both, so ctg takes it only while you
are away. It opens in the terminal when you press a key in the session's tmux
pane, tap 🖥, or have pings muted. Outside tmux ctg can't tell whether you are
there, and waits 2 minutes. In the terminal, Esc before the form opens stops the
turn. A form that asks for a password, token, or another secret always goes to
the terminal.

A posted question arrives at once, on a card with its options, ✅ Accept (the
recommendation), and ✍️ Reply. A tap answers it, typed as
`[answer to 2.3] …`. A terminal message that starts with the item number
closes it too.

The closing questions of a turn arrive together on one card, with ✅ and ✍️
for each and ✅ Accept all. Answers are collected until 📤 Send types them as
one message, one line each (`Q16: …`). Typing that at the terminal answers
them too, and one line can hold several: `Q16: yes. Q17: no.` `ctg mcp`
teaches the model this shape. The card is edited as you go, and shows how
each question ended. Questions that do not fit one message get another card.

A posted or closing question stays open until it is answered or dismissed,
or its session ends. A turn that ends without repeating it does not close
it, and neither does a prompt that does not name it. When the model asks the
same number again, posted or in a reply, the item is updated and there is no
second ping. A number that now stands for a different question does ping.

`/dismiss [num|n|all]` closes items without answering. ✖ Dismiss is on each
card, and Dismiss all is on the pending list whenever something is waiting.
`/cancel` drops a half-typed answer.

### Reading

`/last [N] [agent|chat|full]` shows the selected session's last messages.
10 by default, 50 at most.

| Mode | What you see |
|---|---|
| 💬 Chat | your prompts and the model's text. This is the default. |
| 🤖 Agent | the model's text only |
| 🧰 Full | chat, plus tool calls, their results, and messages to and from other sessions |

📜 Last asks with buttons. A number only moves the mark, a mode sends, and
✍️ asks for a number. Messages are Telegram HTML. A long one is cut into
pages that keep a code block whole. ⏬ More, or `/more`, shows the next
page. Each message names its session, its role, and the time on one line.

`/follow [n] [agent|chat|full]` streams new messages until
`/unfollow [n|all]`. Several sessions can be followed at once, each in its
own mode. A followed row shows 👁 and the mode. 👁 Following lists them.
A streamed message can unfollow that session or open it.

🧰 Full shows a tool as a card: the path, the arguments, and the result.
🧾 Diff is on an edit, a write, and a shell command that changed files, and
on the matching permission card, so a change can be read before Allow once.
A short diff is inline. A long one, or 📄 As file, arrives as a document.

`/grep [n] <text>` searches transcripts, ignoring case. A session number
searches that session. From the list, 🔎 Search covers every session from
the last 30 days, in every config folder. Up to 10 hits. 📜 Around shows the five messages around
one.

The session view shows `ctx` as a percentage of the model's window. The
list does not. There is no cost figure.

### Sending

Text that is not a command goes to the selected session, named in the
header. A busy session holds it until it can take it. You do not have to
interrupt just to queue a follow-up.

With several sessions, reply to a message instead: in Telegram, swipe it or
choose Reply. The text, or a file, goes to the session that message is from, and
the selected session stays selected. A reply to a question answers it. On a card
with several questions the text goes to the session as it is, and closes the
questions it names (`Q16: yes`). A permission or a plan still takes a button. When the
session has ended, or the message is about no session in particular, nothing is
sent and the bot says so. This works for messages of the last 14 days.

Before typing, the bot reads the screen. It types only into an empty prompt
box, on any Claude Code version. The grey prompt Claude Code suggests there
counts as empty. With a dialog open, or text you are typing at the terminal,
nothing is pressed and the bot says why.

`/interrupt <n> [text]` presses Esc, waits until the turn has stopped, then
types the text.

📺 Screen (`/screen`) shows the pane with `↑ ↓ ⏎ Esc Tab` and `1–9`, one
key a tap, and ⌨️ Type for text, slash commands included. The screen is
read again after each key. If it changed before the tap, nothing is pressed.
This works for anything on the screen, a dialog included.

🔒 Secret, on that keyboard, types the next message, deletes it from the
chat at once, and logs only its length. What the bot shows is masked as
`••••` for the next hour. Do not use it for a long-lived secret: the
message still passes through Telegram's servers. A request for text lapses
after five minutes. `/cancel` drops it sooner.

A photo or a document is saved under the selected or replied-to session's
`.ctg-uploads/`, and that directory is added to `.git/info/exclude`, not to
`.gitignore`. The bot can download up to 20 MB. A caption is the prompt,
with the saved path attached. With no caption the file waits for the next
message, and the header shows it waiting. A read-only session receives the
file through the mailbox.

A session can send you files too, with the `send_file` tool: ask it for a
screenshot or a report. PNG and JPEG images arrive at once. For any other file
you first get its name, folder, and size, and it is uploaded when you tap 📤 Send
it. A file that changed since is not sent. The limit is 50 MB. Each send, refusal,
and tap is in the audit log.

Files that commonly hold secrets are refused: `.env` files, private keys, what is
in `~/.ssh` or `~/.aws`, sign-in files of tools such as git, npm, and Claude Code,
and any file with a private key or a well-known kind of token in it, whatever its
name. ctg can't recognise every secret, and doesn't look inside archives or
pictures. That is what the tap is for. The same goes for `ctg send --file`.

🛑 End (`/end`) asks first, and says when a turn or background work is
running. It types `/exit`, with Esc first when the session is busy, waits
for the process to exit, and closes a `claude-*` tmux session that has no
other windows. Otherwise it closes only that pane. A read-only session is
removed from the list. It is not killed.

🔀 Mode (`/mode`) offers Manual, Accept edits, and Plan. Auto and bypass
are never offered. The mode is read from the screen before and after each
Shift+Tab, so the bot reports the mode it landed on. A switch that would
pass through auto waits until the session is idle.

### Starting a session

🆕 New and `/new <name> <folder> [-- <prompt>]` start a fresh tmux session
`claude-<name>` in that folder, in a login shell, so it has the same
environment as a terminal. The name is required: lowercase, at most 40
characters, `my-app` or `my_app`. `MyApp` becomes `my-app`. If that tmux
session already exists, it is selected instead of started again.

The folder stays under your home directory. An exact path starts. A partial
path such as `proj/claude-tel` searches from home, a few levels deep,
skipping hidden directories and dependency directories unless the query
itself has the dot. One match starts. Two to eight become buttons. More
than that asks you to narrow it. A missing folder needs a tap on Create.
A path that resolves outside home is refused. Nothing runs as root.

A session is listed as ⏳ starting until it checks in. In a folder Claude Code
does not trust yet, it first asks whether to trust it. After New, the bot
passes that on, with the folder or repository that would be trusted. 🔐 Trust
takes a second tap, because it lasts. Cancel closes the pane. When the session
has not checked in after 15 seconds for another reason, such as a question
about an MCP server, the bot shows its 📺 Screen.

With several Claude Code config folders, New also asks which account to use,
the last used first. An account is named after its folder: `~/.claude-work`
is `work`, and `~/.claude` is `default`. 👤 Accounts in `/settings` renames
them. ctg starts the session with that folder as `CLAUDE_CONFIG_DIR`. It also
passes on the provider switch, such as `CLAUDE_CODE_USE_BEDROCK`, that it last
saw a session of that account run with. An account it has seen no session of
is marked ⚠️: start one in a terminal first if it needs such a variable.

⏪ Resume and `/resume [text]` list past sessions, newest first, ten a
page, across projects. Text filters the label, the branch, and the folder.
The list leaves out the same sessions the in-terminal picker hides:
subagents, unattended runs, and sessions that were continued elsewhere.
One that is already running is selected. Resume uses the session's original
folder, anywhere that folder still exists and can be read, including
outside home. A missing folder is refused. If the name already belongs to
a different conversation, the bot asks for another.

Resume lists the history of every config folder, and a history that folders
share once. A session is resumed with the account it last ran with, named in
the list. The transcript says which, or the files Claude Code kept for the
session in one of the folders. When neither tells, the bot asks.

The shell wrapper, installed by the `shell` step above, is what puts a
terminal `claude` into tmux. One bare word is a name. A quoted prompt, an
unattended `claude -p`, and a real subcommand keep their old meaning. The
wrapper never resumes. Resume is only from the phone.

### Trust

Only the paired chat is accepted. Every other update is dropped. A second
machine uses its own bot token.

A hook that cannot reach the daemon gives up after about two seconds, and
the session continues on the terminal alone. The hook of an open dialog waits
as long as the dialog is open. The terminal is live meanwhile, and when the
daemon stops the hook ends. After a restart the bot
reports the gap: when it was down, and that items waited.

Every remote action is appended to
`~/.local/state/claude-telegram/audit.jsonl` and kept for 90 days. That is
what was sent, to which session, what was typed, which dialog was answered,
and which keystroke was refused. Secret input is recorded as a length.
Copies of outbound messages are kept for 14 days, with secrets masked.

🩺 Status (`/status`) shows how long the daemon has been up, its version, a
newer release when there is one, the Claude Code versions in use and what
does not work on them, whether the hooks and the MCP server are in each config
folder, whether the service and the shell wrapper are installed and current,
and the last Telegram or tmux error. ⬆️ Update from that view runs `ctg update`. The service restarts, and
the bot then says which version runs.

### Host

🖥 Host (`/host`) shows this machine: CPU use, load and temperature, memory
and swap, GPUs, each disk once with every place it is mounted, failed services,
and the CPU and memory of each session with everything it started. What the
machine has no sensor or tool for is left out. The view changes nothing.

The bot looks at the machine once a minute and pings when a disk passes 90%,
when less than 5% of the memory has been available for 5 minutes, and when a
service fails, the system's or yours. Podman's health checks of containers don't
count as services. A problem is told once, and again only after it has gone away
and come back. What was already wrong when the bot first looked comes in one
message. CPU load never pings. While every session is muted the alerts wait. Host alerts in `/settings` turns them off.

### Versions

Dialog answers rest on how Claude Code runs the `PermissionRequest` hook,
which its docs do not spell out. It was checked on 2.1.356; what was found is
in [`probe/hookwait.md`](probe/hookwait.md). `probe/hookwait.py run` checks it
again on the installed version.

ctg also watches the first real uses on each new version: a question, a
permission prompt, and a plan answered from Telegram, text typed into the
prompt, and the transcript. When one doesn't work, the bot says so once,
with the version, and `/status` shows it until it works. An item whose
answer had no effect goes back to the terminal and offers 📺 Screen.
An allowed command that is still running looks the same as an ignored
answer outside tmux, so there ctg can't tell. A version it can't read, as in
some npm installs, isn't watched.

## Specs

The same features, written for an agent, are closed issues. They record
shipped behavior. They are not a to-do list.

- [#1 Pair the bridge to one chat](https://github.com/mehyaa/claude-telegram/issues/1)
- [#2 List sessions and ping when one needs the owner](https://github.com/mehyaa/claude-telegram/issues/2)
- [#3 Answer pending items from the paired chat](https://github.com/mehyaa/claude-telegram/issues/3)
- [#4 Read and follow a session](https://github.com/mehyaa/claude-telegram/issues/4)
- [#5 Instruct a session and drive its screen](https://github.com/mehyaa/claude-telegram/issues/5)
- [#6 Start and resume sessions](https://github.com/mehyaa/claude-telegram/issues/6)
- [#7 Install, update, and remove the bridge](https://github.com/mehyaa/claude-telegram/issues/7)

## Development

```sh
scripts/test.sh              # gofmt check, go vet, go test
scripts/test.sh -race
scripts/test-claude-tmux.sh  # the tmux wrapper, on a tmux server of its own
```

CI runs that on every push and PR (tmux and shellcheck included). A `v*` tag
runs the release workflow.

Tests run against a fake Bot API (`internal/telegram/fake`) and, for
typing, a stub Claude Code screen (`internal/drive/stubtui`) in a tmux
server of their own. They keep temporary files in `.scratch/tmp`. The installer
is tested against a sandbox `HOME`. `probe/` holds the probes: `start.sh` and
its helpers for the first dialog checks, `hookwait.py` for hooks that wait
beside a dialog, and `live.sh` for a full run against
a real Claude Code session with a fake phone (`probe/faketg`).
