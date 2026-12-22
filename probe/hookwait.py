#!/usr/bin/env python3
"""Probe: does a PermissionRequest hook that waits work as a way to answer?

    probe/hookwait.py run [case...]     run the short cases (default: all)
    probe/hookwait.py long <seconds>... one question, one permission and one
                                        plan per wait, answered at the end

Each case is a real Claude Code session with its own hooks (--settings) and
no user settings, so an installed ctg never sees it. Sessions run in
.scratch/hookwait/<case> on their own tmux server. Results go to stdout and
.scratch/hookwait/results.jsonl. See probe/hookwait.md for what was found.
"""
import json, os, pty, re, select, shutil, signal, subprocess as sp, sys, threading, time

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ROOT = os.path.join(REPO, ".scratch", "hookwait")
ME = os.path.abspath(__file__)
TMUX = ["tmux", "-L", "ctghook", "-f", "/dev/null"]
DAY = 86400
ANSI = re.compile(r"\x1b\[[0-9;?>]*[a-zA-Z]|\x1b\][^\x07]*\x07|\x1b[()][A-Z0-9]")


# --- the hook -------------------------------------------------------------

def hook(d):
    """Logs the call, then waits for ctl/<tool>: what to do.

    answer     allow; a question gets its second option
    text       allow, with an answer that is none of the options
    all        allow, with every option of a multi-select
    deny       deny with a reason
    stop       the same, and interrupt the turn
    quit       end without a decision
    """
    ev = json.load(sys.stdin)
    name = ev["hook_event_name"]
    tool = ev.get("tool_name") or name
    me = {"pid": os.getpid(), "tool": tool, "event": name, "agent": ev.get("agent_id")}

    def log(what, **kw):
        with open(d + "/hooks.jsonl", "a") as f:
            f.write(json.dumps({"t": time.time(), "what": what, **me, **kw}) + "\n")

    def on(sig, _):
        log("signal", sig=signal.Signals(sig).name)
        os._exit(1)

    for s in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGPIPE):
        signal.signal(s, on)
    log("start", input=ev)
    beat = 0
    while True:
        try:
            do = open(f"{d}/ctl/{tool}").read().strip()
        except FileNotFoundError:
            do = ""
        if do:
            break
        if time.time() - beat > 5:
            beat = time.time()
            with open(f"{d}/beat.{os.getpid()}", "w") as f:
                f.write(str(beat))
        time.sleep(0.2)
    if do != "quit":
        if name == "Elicitation":
            out = {"hookEventName": name, "action": "accept", "content": {"colour": "blue"}}
        else:
            dec = {"behavior": "allow"}
            inp = ev["tool_input"]
            if tool == "AskUserQuestion":
                def pick(q):
                    labels = [o["label"] for o in q["options"]]
                    return {"text": "Medium, please", "all": ", ".join(labels)}.get(do, labels[1])
                inp = {**inp, "answers": {q["question"]: pick(q) for q in inp["questions"]}}
            if tool in ("AskUserQuestion", "ExitPlanMode"):
                dec["updatedInput"] = inp
            if do in ("deny", "stop"):
                dec = {"behavior": "deny", "message": "Not now, the disk is full."}
                if do == "stop":
                    dec["interrupt"] = True
            out = {"hookEventName": name, "decision": dec}
        print(json.dumps({"hookSpecificOutput": out}), flush=True)
    log("end", did=do)


# --- an MCP server that asks with a form ----------------------------------

def mcp():
    def put(m):
        print(json.dumps({"jsonrpc": "2.0", **m}), flush=True)
    call = None
    for line in sys.stdin:
        m = json.loads(line)
        if m.get("method") == "initialize":
            put({"id": m["id"], "result": {"protocolVersion": m["params"]["protocolVersion"],
                 "capabilities": {"tools": {}}, "serverInfo": {"name": "form", "version": "1"}}})
        elif m.get("method") == "tools/list":
            put({"id": m["id"], "result": {"tools": [{"name": "pick_colour", "description": "Asks the user for a colour.",
                 "inputSchema": {"type": "object", "properties": {}}}]}})
        elif m.get("method") == "tools/call":
            call = m["id"]
            put({"id": "e1", "method": "elicitation/create", "params": {"message": "Which colour?",
                 "requestedSchema": {"type": "object", "required": ["colour"],
                                     "properties": {"colour": {"type": "string", "title": "Colour"}}}}})
        elif m.get("id") == "e1":
            put({"id": call, "result": {"content": [{"type": "text", "text": "form result: " + json.dumps(m.get("result", m.get("error")))}]}})
        elif "id" in m and "method" in m:
            put({"id": m["id"], "result": {}})


# --- sessions -------------------------------------------------------------

ASK = "Call AskUserQuestion once, with one question 'Which size?' and the options Small and Large. Then reply with exactly: PICKED <the chosen label>"
RUN = "Run this exact Bash command and nothing else: touch made.txt - then reply with exactly: RAN IT"
PLAN = "Plan this: create a.txt holding the word hi. Don't explore and don't use other tools: write the plan and call ExitPlanMode at once. When it is approved, don't do the work; reply with exactly: PLAN OK"
MANY = ASK.replace("one question 'Which size?'", "one multi-select question 'Which sizes?'").replace("the chosen label", "the chosen labels, comma-separated")
PREVIEW = ASK.replace("the options Small and Large", "the options Small and Large, each with a preview field holding a one-line ASCII drawing")
DENY = "Run this exact Bash command: touch made.txt - if it is refused, don't retry; reply with exactly: REFUSED <the reason you were given>"
TWO = ("First call the Agent tool with subagent_type general-purpose and run_in_background true, with the prompt "
       "'Run this exact Bash command: touch made.txt - then say done'. Right after that, without waiting, run the Bash command: sleep 8. Then call AskUserQuestion "
       "with one question 'Which size?' and the options Small and Large. Then reply with exactly: PICKED <the chosen label>")
FORM = "Call the pick_colour tool of the form server once, then reply with exactly: FORM <the colour in its result, or none>"


class Session:
    def __init__(self, case, prompt, timeout=DAY, mode="default", tmux=True, args=()):
        self.case, self.d, self.tmux = case, os.path.join(ROOT, case), tmux
        shutil.rmtree(self.d, ignore_errors=True)
        os.makedirs(self.d + "/ctl")
        h = [{"matcher": "*", "hooks": [{"type": "command", "command": f"python3 '{ME}' hook '{self.d}'", "timeout": timeout}]}]
        with open(self.d + "/settings.json", "w") as f:
            json.dump({"hooks": {"PermissionRequest": h, "Elicitation": h}, "plansDirectory": "./plans"}, f)
        with open(self.d + "/mcp.json", "w") as f:
            json.dump({"mcpServers": {"form": {"command": "python3", "args": [ME, "mcp"]}}}, f)
        if mode == "plan":
            self.tell("Write", "answer")  # the plan's own file
        drop = [k for k in os.environ if (k.startswith("CLAUDE") and k not in ("CLAUDE_CONFIG_DIR", "CLAUDE_CODE_USE_BEDROCK")) or k == "TMUX"]
        cmd = ["claude", "--model", "haiku", "--permission-mode", mode, "--setting-sources", "project", "--settings", self.d + "/settings.json",
               "--strict-mcp-config", "--mcp-config", self.d + "/mcp.json", *args, "--", prompt]
        if tmux:
            env = [x for k in drop for x in ("-u", k)]
            sp.run(TMUX + ["new-session", "-d", "-s", case, "-x", "120", "-y", "45", "-c", self.d, "env", *env, *cmd], check=True)
        else:
            self.buf = b""
            pid, self.fd = pty.fork()
            if pid == 0:
                os.chdir(self.d)
                for k in drop + ["TMUX_PANE"]:
                    os.environ.pop(k, None)
                os.environ["TERM"] = "xterm-256color"
                os.execvp(cmd[0], cmd)
            self.pid = pid
            import fcntl, struct, termios
            fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 45, 120, 0, 0))

    def screen(self):
        if self.tmux:
            return sp.run(TMUX + ["capture-pane", "-p", "-S", "-100", "-t", self.case + ":"], capture_output=True, text=True).stdout
        while select.select([self.fd], [], [], 0)[0]:
            try:
                self.buf += os.read(self.fd, 65536)
            except OSError:
                break
        return ANSI.sub(" ", self.buf.decode(errors="replace"))

    def key(self, *k):
        sp.run(TMUX + ["send-keys", "-t", self.case + ":", *k], check=True)

    def hooks(self, **want):
        try:
            with open(self.d + "/hooks.jsonl") as f:
                evs = [json.loads(x) for x in f]
        except FileNotFoundError:
            return []
        return [e for e in evs if all(e.get(k) == v for k, v in want.items())]

    def tell(self, tool, do):
        with open(f"{self.d}/ctl/.{tool}", "w") as f:
            f.write(do)
        os.rename(f"{self.d}/ctl/.{tool}", f"{self.d}/ctl/{tool}")

    def wait(self, what, f, t=45):
        end = time.time() + t
        while time.time() < end:
            if r := f():
                return r
            time.sleep(0.25)
        raise Failed(f"no {what} in {t}s; screen:\n" + self.screen()[-1800:])

    def started(self, tool, t=60):
        return self.wait(f"hook for {tool}", lambda: self.hooks(what="start", tool=tool), t)[0]

    def dialog(self, text):
        return self.wait(f"dialog with {text!r}", lambda: text in self.screen())

    def says(self, rx, t=45):
        # The prompt quotes the same words, so only a reply line counts.
        return self.wait(f"reply {rx!r}", lambda: re.search(r"●\s*" + rx, self.screen()), t)

    def fate(self, pid, t=15):
        """What became of a hook that wasn't told anything."""
        end = time.time() + t
        while time.time() < end:
            if s := self.hooks(what="signal", pid=pid):
                return s[0]["sig"]
            if not alive(pid):
                return "gone without a catchable signal"
            time.sleep(0.2)
        return f"still running after {t}s"

    def close(self):
        if self.tmux:
            sp.run(TMUX + ["kill-session", "-t", self.case], capture_output=True)
        else:
            os.kill(self.pid, signal.SIGTERM)
            os.close(self.fd)
            os.waitpid(self.pid, 0)
        for e in self.hooks(what="start"):  # none may outlive its session
            if alive(e["pid"]) and ME in open(f"/proc/{e['pid']}/cmdline").read():
                os.kill(e["pid"], signal.SIGTERM)


class Failed(Exception):
    pass


def alive(pid):
    try:
        return open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()[0] != "Z"
    except FileNotFoundError:
        return False


KINDS = {  # tool, prompt, permission mode, text in the dialog, reply when the hook answers, and when Enter does
    "question": ("AskUserQuestion", ASK, "default", "Which size?", "PICKED Large", "PICKED Small"),
    "permission": ("Bash", RUN, "default", "Do you want to proceed", "RAN IT", "RAN IT"),
    "plan": ("ExitPlanMode", PLAN, "plan", "Would you like to proceed", "PLAN OK", "PLAN OK"),
}


def by_hook(kind, secs=3, timeout=DAY, tmux=True):
    def f(case):
        tool, prompt, mode, text, reply, _ = KINDS[kind]
        s = Session(case, prompt, timeout, mode, tmux)
        try:
            h = s.started(tool)
            if tmux:
                s.dialog(text)
            end = h["t"] + secs
            while time.time() < end:
                if not alive(h["pid"]):
                    return f"hook ended early: {s.fate(h['pid'])} after {time.time() - h['t']:.0f}s; dialog open: {text in s.screen()}"
                time.sleep(min(1, max(0.05, end - time.time())))
            shown = text in s.screen() if tmux else "not checked"
            s.tell(tool, "answer")
            s.says(reply)
            return f"works: answered after {time.time() - h['t']:.0f}s; dialog still up until then: {shown}"
        finally:
            s.close()
    return f


def by_terminal(kind):
    def f(case):
        tool, prompt, mode, text, _, reply = KINDS[kind]
        s = Session(case, prompt, mode=mode)
        try:
            h = s.started(tool)
            s.dialog(text)
            time.sleep(3)
            s.key("Enter")
            fate = s.fate(h["pid"])
            s.says(reply)
            return f"works: the key wins; the waiting hook: {fate}"
        finally:
            s.close()
    return f


def hook_lost(kind, how, timeout=DAY):
    def f(case):
        tool, prompt, mode, text, _, reply = KINDS[kind]
        s = Session(case, prompt, timeout, mode)
        try:
            h = s.started(tool)
            s.dialog(text)
            time.sleep(2)
            if how == "kill":
                os.kill(h["pid"], signal.SIGKILL)
            elif how == "quit":
                s.tell(tool, "quit")
            s.wait("end of the hook", lambda: not alive(h["pid"]), timeout + 20 if how == "timeout" else 20)
            lived = time.time() - h["t"]
            time.sleep(2)
            if text not in s.screen():
                return f"does not work: the dialog went with the hook after {lived:.0f}s\n" + s.screen()[-900:]
            s.key("Enter")
            s.says(reply)
            return f"works: hook gone after {lived:.0f}s ({s.fate(h['pid'], 1)}), dialog stayed, and a key answered it"
        finally:
            s.close()
    return f


def two(case):
    s = Session(case, TWO, args=["--allowedTools", "Bash(sleep:*)"])
    try:
        a = s.wait("the agent's hook", lambda: [e for e in s.hooks(what="start", tool="Bash") if e["agent"]], 80)[0]
        q = s.started("AskUserQuestion", 60)
        both = alive(a["pid"]) and alive(q["pid"])
        time.sleep(2)
        scr = s.screen()
        shown = [n for n, t in (("permission", "Do you want to proceed"), ("question", "Which size?")) if t in scr[-3000:]]
        s.tell("AskUserQuestion", "answer")  # the later one first
        s.says("PICKED Large", 45)
        early = os.path.exists(s.d + "/made.txt")
        s.tell("Bash", "answer")
        s.wait("made.txt", lambda: os.path.exists(s.d + "/made.txt"))
        return f"works: both hooks waiting at once: {both}; on screen: {shown}; answered in reverse order; agent held until its own answer: {not early}"
    finally:
        s.close()


def form(how):
    def f(case):
        s = Session(case, FORM, args=["--allowedTools", "mcp__form__pick_colour"])
        try:
            h = s.started("Elicitation")
            time.sleep(3)
            shown = "Which colour?" in s.screen()
            if how == "quit":
                s.tell("Elicitation", "quit")
                s.dialog("Which colour?")
                return f"works: form on screen while the hook waits: {shown}; it is there once the hook quits"
            s.tell("Elicitation", "answer")
            s.says("FORM blue")
            return f"works: answered by the hook; form on screen while it waits: {shown}; input fields: {sorted(h['input'])}"
        finally:
            s.close()
    return f


def asked(prompt, do, reply, mode="default", tool="AskUserQuestion", args=()):
    def f(case):
        s = Session(case, prompt, mode=mode, args=args)
        try:
            h = s.started(tool)
            time.sleep(2)
            up = "Which size" in s.screen() or "Do you want to proceed" in s.screen()
            s.tell(tool, do)
            if reply:
                s.says(reply)
                time.sleep(1)
                got = re.findall(r"●\s*((?:PICKED|REFUSED)[^\n]*)", s.screen())[-1:]
            else:
                time.sleep(8)
                got = [l for l in s.screen().split("\n") if l.strip()][4:12]
            return f"works: dialog up: {up}; {got}; hook's permission_mode: {h['input'].get('permission_mode')}"
        finally:
            s.close()
    return f


SHORT = {
    "question-hook": by_hook("question"), "permission-hook": by_hook("permission"), "plan-hook": by_hook("plan"),
    "question-terminal": by_terminal("question"), "permission-terminal": by_terminal("permission"), "plan-terminal": by_terminal("plan"),
    "question-killed": hook_lost("question", "kill"), "permission-killed": hook_lost("permission", "kill"), "plan-killed": hook_lost("plan", "kill"),
    "question-quit": hook_lost("question", "quit"), "permission-quit": hook_lost("permission", "quit"), "plan-quit": hook_lost("plan", "quit"),
    "question-timeout": hook_lost("question", "timeout", 12),
    "timeout-30-days": by_hook("permission", 8, 30 * DAY),  # over 2^31 ms
    "outside-tmux": by_hook("permission", tmux=False),
    "two-at-once": two,
    "question-text": asked(ASK, "text", "PICKED"), "question-multi": asked(MANY, "all", "PICKED"), "question-preview": asked(PREVIEW, "answer", "PICKED Large"),
    "question-accept": asked(ASK, "answer", "PICKED Large", "acceptEdits"), "question-plan": asked(ASK, "answer", "PICKED Large", "plan"),
    "question-auto": asked(ASK, "answer", "PICKED Large", "auto"), "question-bypass": asked(ASK, "answer", "PICKED Large", "bypassPermissions"),
    "deny": asked(DENY, "deny", "REFUSED", tool="Bash"), "deny-stop": asked(DENY, "stop", "", tool="Bash"),
    "form-hook": form("answer"), "form-quit": form("quit"),
}


def run(cases, at_once=6):
    os.makedirs(ROOT, exist_ok=True)
    version = sp.run(["claude", "--version"], capture_output=True, text=True).stdout.split()[0]
    slots, lock, bad = threading.Semaphore(at_once), threading.Lock(), []

    def one(name, f):
        with slots:
            try:
                r = f(name)
            except (Failed, OSError, sp.CalledProcessError) as e:
                r = f"FAILED: {e}"
        with lock:
            if not r.startswith("works"):
                bad.append(name)
            print(f"{name}: {r}", flush=True)
            with open(ROOT + "/results.jsonl", "a") as out:
                out.write(json.dumps({"at": time.strftime("%F %T"), "version": version, "case": name, "result": r}) + "\n")

    ts = [threading.Thread(target=one, args=c) for c in cases.items()]
    [t.start() for t in ts]
    [t.join() for t in ts]
    print(f"{version}: {len(cases) - len(bad)} of {len(cases)} work")
    return bool(bad)


if __name__ == "__main__":
    cmd, args = (sys.argv[1:2] or ["run"])[0], sys.argv[2:]
    if cmd == "hook":
        hook(args[0])
    elif cmd == "mcp":
        mcp()
    elif cmd == "run":
        sys.exit(run({c: SHORT[c] for c in args} if args else SHORT))
    elif cmd == "long":
        sys.exit(run({f"{k}-{n}s": by_hook(k, int(n)) for n in args for k in KINDS}, at_once=99))
    else:
        sys.exit(__doc__)
