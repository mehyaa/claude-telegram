// Command stubtui draws Claude Code's prompt box and takes keys the way
// Claude Code 2.1.308 does, so typing can be tested in a real tmux without a
// model.
//
//	stubtui <log> prompt|slowprompt|busy|permission|trust [spec-json]
//
// slowprompt keeps a sent prompt on screen for 500 ms before clearing it.
// busy is the prompt with a turn running, which Esc stops. Like Claude Code,
// the stub reads Esc and a character arriving together as Alt+character.
// permission is an open dialog, for the remote keyboard and for what must not
// be typed into; it takes {"title": …, "body": […], "options": […]}.
// trust asks whether to trust the folder in {"title": …}; Yes leads to the
// prompt, No ends the program.
// Every key and every outcome is appended to <log> as a JSON line. After a
// dialog ends the stub shows an empty prompt box.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const width = 120

var rule = strings.Repeat("─", width)

type app struct {
	log  *os.File
	mode string

	cursor int

	// permission
	title   string
	body    []string
	options []string
	amend   bool
	reason  string

	// prompt
	prompt  string
	history []string
	busy    bool
	slow    bool
	clearAt time.Time // slowprompt: when the sent prompt leaves the screen
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: stubtui <log> <mode> [spec]")
		os.Exit(2)
	}
	log, err := os.OpenFile(os.Args[1], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	a := &app{log: log, mode: os.Args[2], cursor: 1}
	switch a.mode {
	case "busy":
		a.mode, a.busy = "prompt", true
	case "slowprompt":
		a.mode, a.slow = "prompt", true
	}
	spec := []byte("{}")
	if len(os.Args) > 3 {
		spec = []byte(os.Args[3])
	}
	if a.mode == "permission" || a.mode == "trust" {
		var in struct {
			Title   string
			Body    []string
			Options []string
		}
		if err := json.Unmarshal(spec, &in); err != nil {
			panic(err)
		}
		a.title, a.body, a.options = in.Title, in.Body, in.Options
	}

	restore := makeRaw(0)
	defer restore()
	os.Stdout.WriteString("\x1b[?2004h") // ask for bracketed paste
	a.draw()
	chunks := make(chan string)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(chunks)
				return
			}
			chunks <- string(buf[:n])
		}
	}()
	var pasting bool
	var pasted strings.Builder
	for {
		var tick <-chan time.Time
		if !a.clearAt.IsZero() {
			tick = time.After(time.Until(a.clearAt))
		}
		var in string
		var ok bool
		select {
		case in, ok = <-chunks:
			if !ok {
				return
			}
		case <-tick:
			a.clearAt, a.prompt = time.Time{}, ""
			a.draw()
			continue
		}
		// A lone Esc may start Alt+key: like a terminal app, wait a moment
		// for the rest.
		for strings.HasSuffix(in, "\x1b") && !pasting {
			select {
			case more, ok := <-chunks:
				if !ok {
					return
				}
				in += more
				continue
			case <-time.After(100 * time.Millisecond):
			}
			break
		}
		for in != "" {
			if pasting {
				end := strings.Index(in, "\x1b[201~")
				if end < 0 {
					pasted.WriteString(in)
					in = ""
					continue
				}
				pasted.WriteString(in[:end])
				in = in[end+len("\x1b[201~"):]
				pasting = false
				text := strings.ReplaceAll(pasted.String(), "\r", "\n")
				a.record(map[string]any{"paste": text})
				a.typed(text)
				pasted.Reset()
				continue
			}
			key, rest := nextKey(in)
			in = rest
			if key == "paste-start" {
				pasting = true
				continue
			}
			a.record(map[string]any{"key": key})
			a.press(key)
		}
		a.draw()
	}
}

// nextKey splits the first key off the input.
func nextKey(in string) (string, string) {
	for seq, name := range map[string]string{
		"\x1b[200~": "paste-start", "\x1b[A": "Up", "\x1b[B": "Down",
		"\x1b[C": "Right", "\x1b[D": "Left", "\x1b[Z": "BTab",
	} {
		if strings.HasPrefix(in, seq) {
			return name, in[len(seq):]
		}
	}
	switch in[0] {
	case 0x1b:
		if len(in) > 1 && in[1] >= ' ' && in[1] != '[' {
			return "Alt+" + in[1:2], in[2:]
		}
		return "Escape", in[1:]
	case '\r', '\n':
		return "Enter", in[1:]
	case '\t':
		return "Tab", in[1:]
	case 0x7f, 0x08:
		return "BSpace", in[1:]
	}
	r := []rune(in)
	return string(r[0]), string(r[1:])
}

func (a *app) record(v map[string]any) {
	b, _ := json.Marshal(v)
	a.log.Write(append(b, '\n'))
}

func (a *app) done(v map[string]any) {
	v["done"] = true
	a.record(v)
	a.mode = "prompt"
}

func (a *app) press(key string) {
	switch a.mode {
	case "permission":
		a.pressPermission(key)
	case "trust":
		switch {
		case key == "Down":
			a.cursor = 2
		case key == "Up":
			a.cursor = 1
		case key == "Enter" && a.cursor == 2:
			a.done(map[string]any{"trust": a.title})
		case key == "Enter" || key == "Escape":
			os.Exit(1)
		}
	case "prompt":
		a.pressPrompt(key)
	}
}

func digit(key string) int {
	if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
		return int(key[0] - '0')
	}
	return 0
}

// printable is a key that types a character; digits too.
func printable(key string) bool {
	r := []rune(key)
	return len(r) == 1 && r[0] >= ' ' && r[0] != 0x7f
}

// permission

func (a *app) pressPermission(key string) {
	last := len(a.options)
	if a.amend && printable(key) {
		a.reason += key
		return
	}
	if a.amend && key == "BSpace" {
		if r := []rune(a.reason); len(r) > 0 {
			a.reason = string(r[:len(r)-1])
		}
		return
	}
	switch {
	case key == "Escape":
		a.done(map[string]any{"permission": "deny"})
	case key == "Down":
		a.cursor = min(a.cursor+1, last)
	case key == "Up":
		a.cursor = max(a.cursor-1, 1)
	case key == "Tab" && a.cursor == last:
		a.amend = true
	case key == "Enter" && a.amend:
		a.done(map[string]any{"permission": "deny", "reason": a.reason})
	case key == "Enter":
		a.choose(a.cursor)
	case digit(key) >= 1 && digit(key) <= last:
		a.choose(digit(key))
	}
}

func (a *app) choose(k int) {
	switch k {
	case 1:
		a.done(map[string]any{"permission": "allow"})
	case len(a.options):
		a.done(map[string]any{"permission": "deny"})
	default:
		a.done(map[string]any{"permission": "option", "option": k})
	}
}

func cur(on bool) string {
	if on {
		return "❯ "
	}
	return "  "
}

func (a *app) drawTrust() []string {
	return []string{
		rule, " Trust this folder?", "", " " + a.title, "", " Files here can run code without asking. Learn more", "",
		" " + cur(a.cursor == 1) + "No, exit", " " + cur(a.cursor == 2) + "Yes, I trust this folder", "",
		" enter to confirm · esc to cancel",
	}
}

func (a *app) drawPermission() []string {
	l := []string{rule, " " + a.title}
	dash := strings.Repeat("╌", width)
	l = append(l, dash)
	for _, b := range a.body {
		l = append(l, " "+b)
	}
	l = append(l, dash, " Do you want to proceed?")
	for k, o := range a.options {
		if k == len(a.options)-1 && a.amend {
			o = "No, and tell Claude what to do differently"
			if a.reason != "" {
				o = "No, " + a.reason
			}
		}
		l = append(l, fmt.Sprintf(" %s%d. %s", cur(a.cursor == k+1), k+1, o))
	}
	hint := " Esc to cancel · Tab to amend"
	if a.amend {
		hint = " Esc to cancel"
	}
	return append(l, "", hint)
}

// prompt

func (a *app) typed(text string) {
	if a.mode == "prompt" {
		a.prompt += text
	}
}

func (a *app) pressPrompt(key string) {
	switch {
	case key == "Enter":
		a.done(map[string]any{"prompt": a.prompt})
		a.history = append(a.history, "❯ "+strings.ReplaceAll(a.prompt, "\n", "\n  "), "● ok", "")
		if a.slow {
			a.clearAt = time.Now().Add(500 * time.Millisecond)
		} else {
			a.prompt = ""
		}
	case key == "Escape" && a.busy:
		a.busy = false
		a.done(map[string]any{"interrupted": true})
	case key == "Escape":
		a.done(map[string]any{"escape": true})
	case key == "BSpace":
		if r := []rune(a.prompt); len(r) > 0 {
			a.prompt = string(r[:len(r)-1])
		}
	case printable(key):
		a.prompt += key
	}
}

func (a *app) drawPrompt() []string {
	l := []string{" ▐▛███▜▌   Stub Claude Code v2.1.308", ""}
	l = append(l, a.history...)
	status := "  ⏸ manual mode on · ? for shortcuts"
	if a.busy {
		l = append(l, "✢ Working… (12s · ↓ 80 tokens)")
		status = "  ⏸ manual mode on · esc to interrupt"
	}
	lines := strings.Split(a.prompt, "\n")
	// The live prompt box has a no-break space after ❯; echoes don't.
	l = append(l, rule, "❯\u00a0"+lines[0])
	for _, c := range lines[1:] {
		l = append(l, "  "+c)
	}
	return append(l, rule, status)
}

func (a *app) draw() {
	var l []string
	switch a.mode {
	case "permission":
		l = a.drawPermission()
	case "trust":
		l = a.drawTrust()
	default:
		l = a.drawPrompt()
	}
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	for i, line := range l {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
	}
	os.Stdout.WriteString(b.String())
}

func makeRaw(fd int) func() {
	var t syscall.Termios
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCGETS, uintptr(unsafe.Pointer(&t))); e != 0 {
		panic(e)
	}
	old := t
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCSETS, uintptr(unsafe.Pointer(&t))); e != 0 {
		panic(e)
	}
	return func() {
		syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCSETS, uintptr(unsafe.Pointer(&old)))
	}
}
