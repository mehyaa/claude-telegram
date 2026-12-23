package daemon

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mehyaa/claude-telegram/internal/accounts"
	"github.com/mehyaa/claude-telegram/internal/install"
	"github.com/mehyaa/claude-telegram/internal/launch"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// account is what ctg knows of a config folder.
type account struct {
	Label string `json:"label,omitempty"` // the owner's name for it
	// Use holds the variables from providers that its sessions run with. They
	// decide who pays, and the folder doesn't show them.
	Use  map[string]string `json:"use,omitempty"`
	Seen bool              `json:"seen,omitempty"` // a session was seen, so Use is known
}

const useVar = "CLAUDE_CODE_USE_"

// providers are what follows useVar in the variables that send a session to
// another provider than Anthropic's own sign-in.
var providers = []string{"ANTHROPIC_AWS", "ANTHROPIC_GOOGLE_CLOUD", "BEDROCK", "FOUNDRY", "GATEWAY", "MANTLE", "VERTEX"}

// isOff is a value that leaves such a switch off.
func isOff(v string) bool {
	return slices.Contains([]string{"", "0", "false", "no", "off"}, strings.ToLower(v))
}

func (d *Daemon) folders() []accounts.Folder {
	return install.Folders(d.home(), filepath.Join(d.cfg.Paths.StateDir, "installed.json"))
}

// histories are the projects folders, each once.
func (d *Daemon) histories() []string {
	var out []string
	for _, f := range d.folders() {
		if p := f.Projects(); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// folder is the config folder at path. When there is only one, it is that.
func (d *Daemon) folder(path string) (accounts.Folder, bool) {
	all := d.folders()
	if len(all) == 1 {
		return all[0], true
	}
	for _, f := range all {
		if f.Path == path {
			return f, true
		}
	}
	return accounts.Folder{}, false
}

// environ reads a process's environment as it was when it started.
func environ(pid int) []string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil
	}
	var out []string
	for kv := range bytes.SplitSeq(b, []byte{0}) {
		out = append(out, string(kv))
	}
	return out
}

// noteAccount learns from a running session which config folder it uses, and
// what else its account is run with.
func (d *Daemon) noteAccount(s *session) {
	if s.PID == 0 {
		return
	}
	env := d.cfg.Environ(s.PID)
	if len(env) == 0 {
		return
	}
	path, use := filepath.Join(d.home(), ".claude"), map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case k == accounts.EnvVar && v != "":
			path = filepath.Clean(v)
		case strings.HasPrefix(k, useVar) && slices.Contains(providers, k[len(useVar):]) && !isOff(v):
			use[k] = v
		}
	}
	s.Account = path
	a := d.account(path)
	a.Use, a.Seen = use, true
}

func (d *Daemon) account(path string) *account {
	if d.st.Accounts == nil {
		d.st.Accounts = map[string]*account{}
	}
	if d.st.Accounts[path] == nil {
		d.st.Accounts[path] = &account{}
	}
	return d.st.Accounts[path]
}

// accountLabel is the owner's name for a config folder, or one made from its
// path: ~/.claude-work is work.
func (d *Daemon) accountLabel(f accounts.Folder) string {
	if a := d.st.Accounts[f.Path]; a != nil && a.Label != "" {
		return a.Label
	}
	if f.Default() {
		return "default"
	}
	base := strings.TrimPrefix(filepath.Base(f.Path), ".")
	return telegram.Clip(strings.TrimPrefix(base, "claude-"), labelMax)
}

// unseenNote warns that ctg could start a session with the wrong settings,
// and so on the wrong bill.
const unseenNote = "⚠️ ctg hasn't seen a session of that account yet. If you start it with more than its config folder, such as Bedrock, start one in the terminal first"

func (d *Daemon) seen(f accounts.Folder) bool {
	a := d.st.Accounts[f.Path]
	return a != nil && a.Seen
}

// withAccount ends the line that says a session starts, when there is more
// than one account.
func (d *Daemon) withAccount(f accounts.Folder) string {
	if len(d.folders()) < 2 {
		return ""
	}
	out := " with account " + d.accountLabel(f)
	if !d.seen(f) {
		out += ".\n" + unseenNote
	}
	return out
}

// accountEnv is the environment that makes claude use a config folder. With
// one account the login shell decides, as in a terminal.
func (d *Daemon) accountEnv(f accounts.Folder) string {
	if len(d.folders()) < 2 {
		return ""
	}
	unset, env := []string{accounts.EnvVar}, map[string]string{}
	for path, a := range d.st.Accounts {
		for k, v := range a.Use {
			if !slices.Contains(unset, k) {
				unset = append(unset, k)
			}
			if path == f.Path {
				env[k] = v
			}
		}
	}
	slices.Sort(unset)
	if !f.Default() {
		env[accounts.EnvVar] = f.Path
	}
	return launch.With(unset, env)
}

// folderKey stands for a config folder in button data.
func folderKey(f accounts.Folder) string {
	h := fnv.New32a()
	h.Write([]byte(f.Path))
	return fmt.Sprintf("%08x", h.Sum32())
}

// askAccount offers the accounts, the one /new used last first.
func (d *Daemon) askAccount(text, op string) {
	var rows [][]telegram.InlineKeyboardButton
	note := ""
	for _, f := range d.folders() {
		label := "👤 " + d.accountLabel(f)
		if !d.seen(f) {
			label += " ⚠️"
			note = "\n" + unseenNote + "."
		}
		r := row(button(label, op+":a:"+folderKey(f)))
		if f.Path == d.st.LastNew {
			rows = slices.Insert(rows, 0, r)
		} else {
			rows = append(rows, r)
		}
	}
	d.reply(text+note, keyboard(rows...))
}

func (d *Daemon) pickAccount(op, key string) {
	folders := d.folders()
	i := slices.IndexFunc(folders, func(f accounts.Folder) bool { return folderKey(f) == key })
	if i < 0 {
		d.reply("That account's folder is gone.", nil)
		return
	}
	f := folders[i]
	switch {
	case op == "an":
		d.st.Await = &awaiting{Action: "account", Key: f.Path, Until: d.now().Add(awaitFor)}
		d.ask("✍️ Send a short name for "+launch.Short(d.home(), f.Path)+", now "+d.accountLabel(f)+".", "account name")
	case op == "na" && d.draft != nil && d.draft.Kind == "new" && d.draft.Dir != "":
		d.draft.Account, d.st.LastNew = f.Path, f.Path
		d.startNew(d.draft.Dir)
	case op == "ra" && d.draft != nil && d.draft.Past != nil && d.draft.Name != "":
		d.startResume(*d.draft.Past, d.draft.Name, f.Path)
	default:
		d.reply("That question is out of date. Send /new or /resume to start again.", nil)
	}
}

func (d *Daemon) renameAccount(path, text string) {
	label := telegram.Clip(oneLine(text), labelMax)
	for _, f := range d.folders() {
		if f.Path != path && d.accountLabel(f) == label {
			d.reply("Another account is called "+label+" already.", nil)
			return
		}
	}
	if label != "" {
		d.account(path).Label = label
	}
	d.sendView(d.accountsView())
}

// accountsView is 👤 Accounts, from the settings.
func (d *Daemon) accountsView() view {
	var b strings.Builder
	b.WriteString(d.header() + "\n\n👤 Accounts\n")
	var rows [][]telegram.InlineKeyboardButton
	for _, f := range d.folders() {
		fmt.Fprintf(&b, "%s · %s", d.accountLabel(f), launch.Short(d.home(), f.Path))
		if a := d.st.Accounts[f.Path]; a != nil {
			for _, k := range slices.Sorted(maps.Keys(a.Use)) {
				b.WriteString(" · " + strings.ToLower(strings.TrimPrefix(k, useVar)))
			}
		}
		b.WriteString("\n")
		rows = append(rows, row(button("✍️ "+d.accountLabel(f), "an:a:"+folderKey(f))))
	}
	b.WriteString("\nTap one to rename it.")
	return view{b.String(), keyboard(append(rows, row(button("« Settings", "st:a")))...)}
}
