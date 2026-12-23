package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mehyaa/claude-telegram/internal/launch"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// put writes a file under the test's home folder.
func (h *harness) put(name, text string) {
	h.t.Helper()
	p := filepath.Join(filepath.Dir(h.paths.Socket), name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// severalAccounts makes ~/.claude and ~/.claude-work, which share a history,
// ~/.claude-aws, which shares it and work's account, and ~/.claude-own.
func (h *harness) severalAccounts() (home string) {
	home = filepath.Dir(h.paths.Socket)
	for dir, id := range map[string]string{"": "a-1", ".claude-work/": "a-2", ".claude-aws/": "a-2", ".claude-own/": "a-3"} {
		h.put(dir+".claude.json", fmt.Sprintf(`{"oauthAccount":{"accountUuid":%q}}`, id))
	}
	h.put(".claude/projects/x", "")
	for _, d := range []string{"work", "aws"} {
		if err := os.Symlink(filepath.Join(home, ".claude", "projects"), filepath.Join(home, ".claude-"+d, "projects")); err != nil {
			h.t.Fatal(err)
		}
	}
	return home
}

func (h *harness) past(dir, cwd, id, title, account, text string) {
	h.t.Helper()
	os.MkdirAll(cwd, 0o755)
	h.put(filepath.Join(dir, "projects", launch.Slug(cwd), id+".jsonl"), fmt.Sprintf(
		"{\"type\":\"user\",\"cwd\":%q,\"message\":{\"role\":\"user\",\"content\":%q}}\n{\"customTitle\":%q}\n{\"type\":\"session-owner\",\"accountUuid\":%q}\n",
		cwd, text, title, account))
}

func TestResumeUnderItsAccount(t *testing.T) {
	const (
		byOwner = "11111111-1111-4111-8111-111111111111"
		alone   = "22222222-2222-4222-8222-222222222222"
		byTrace = "33333333-3333-4333-8333-333333333333"
		unclear = "44444444-4444-4444-8444-444444444444"
	)
	h := newHarness(t).paired()
	home := h.severalAccounts()
	cwd := filepath.Join(home, "api")
	h.past(".claude", cwd, byOwner, "one", "a-1", "first needle")
	h.past(".claude-own", cwd, alone, "two", "", "second needle")
	h.past(".claude", cwd, byTrace, "three", "a-2", "x")
	h.put(".claude-aws/file-history/"+byTrace+"/x", "")
	h.past(".claude", cwd, unclear, "four", "a-2", "x")
	rec := &recTmux{}
	h.cfgEdit = func(c *Config) {
		c.Tmux = rec.run
		c.Environ = func(int) []string {
			return []string{"CLAUDE_CONFIG_DIR=" + home + "/.claude-aws", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_USE_VERTEX=0", "CLAUDE_CODE_USE_POWERSHELL_TOOL=1", "ANTHROPIC_API_KEY=secret"}
		}
	}
	h.start()
	h.register("aaaa1111", 101, "/work/a", "%1") // shows what aws runs with

	h.tg.Send(owner, "/resume")
	list := h.tg.Next(t)
	for _, want := range []string{" · 👤 default\n", " · 👤 own\n", " · 👤 aws\n"} {
		if strings.Count(list.Text+"\n", want) != 1 {
			t.Fatalf("want one %q in\n%s", want, list.Text)
		}
	}
	for _, title := range []string{"one", "two", "three", "four"} {
		if strings.Count(list.Text, "· "+title+" ·") != 1 {
			t.Fatalf("%s isn't listed once:\n%s", title, list.Text)
		}
	}
	resume := func(id string) fake.Sent {
		t.Helper()
		h.tg.Tap(owner, list.MessageID, "rr:a:"+id)
		h.tg.Answered(t)
		return h.tg.Next(t)
	}
	command := func(want string) {
		t.Helper()
		if !strings.HasSuffix(rec.command(), want) {
			t.Fatalf("command %s\nwant …%s", rec.command(), want)
		}
	}
	if m := resume(byOwner); !strings.HasPrefix(m.Text, "⏪ Resuming claude-one in ~/api with account default.") {
		t.Fatalf("%q", m.Text)
	}
	command("-lic exec env -u CLAUDE_CODE_USE_BEDROCK -u CLAUDE_CONFIG_DIR claude --resume '" + byOwner + "'")
	resume(alone)
	command("-lic exec env -u CLAUDE_CODE_USE_BEDROCK CLAUDE_CONFIG_DIR='" + home + "/.claude-own' claude --resume '" + alone + "'")
	if m := resume(byTrace); m.Text != "⏪ Resuming claude-three in ~/api with account aws." {
		t.Fatalf("%q", m.Text)
	}
	command("-lic exec env CLAUDE_CODE_USE_BEDROCK='1' CLAUDE_CONFIG_DIR='" + home + "/.claude-aws' claude --resume '" + byTrace + "'")

	ask := resume(unclear)
	if !strings.HasPrefix(ask.Text, "ctg can't tell which account four ran with.") || ask.Buttons()["👤 work ⚠️"] == "" {
		t.Fatalf("%q %v", ask.Text, ask.Buttons())
	}
	h.tg.Tap(owner, ask.MessageID, ask.Buttons()["👤 work ⚠️"])
	h.expectPrefix(owner, "⏪ Resuming claude-four in ~/api with account work.\n⚠️ ctg hasn't seen")
	command("CLAUDE_CONFIG_DIR='" + home + "/.claude-work' claude --resume '" + unclear + "'")

	h.tg.Send(owner, "/grep needle")
	hits := h.until("hits", func(m fake.Sent) bool { return strings.Contains(m.Text, "🔎 Search") }).Text
	if strings.Count(hits, "first needle") != 1 || strings.Count(hits, "second needle") != 1 {
		t.Fatalf("%s", hits)
	}
}

func TestNewAsksForTheAccount(t *testing.T) {
	h := newHarness(t).paired()
	home := h.severalAccounts()
	h.put("api/x", "")
	rec := &recTmux{}
	h.cfgEdit = func(c *Config) { c.Tmux = rec.run }
	h.start()
	for i, name := range []string{"one", "two"} {
		h.tg.Send(owner, "/new "+name+" "+home+"/api -- hi")
		ask := h.tg.Next(t)
		if !strings.HasPrefix(ask.Text, "Which account for "+name+"?") || strings.Contains(rec.command(), "claude-"+name) {
			t.Fatalf("%q, ran %s", ask.Text, rec.command())
		}
		if first := ask.Keyboard.InlineKeyboard[0][0].Text; i == 1 && first != "👤 own ⚠️" {
			t.Fatalf("the last used isn't first: %s", first)
		}
		h.tg.Tap(owner, ask.MessageID, ask.Buttons()["👤 own ⚠️"])
		h.expectPrefix(owner, "🆕 Starting claude-"+name+" in ~/api with account own.")
		if want := "CLAUDE_CONFIG_DIR='" + home + "/.claude-own' claude --name '" + name + "' 'hi'"; !strings.HasSuffix(rec.command(), want) {
			t.Fatalf("command %s", rec.command())
		}
		if i == 0 {
			h.tg.Tap(owner, ask.MessageID, ask.Buttons()["👤 own ⚠️"])
			h.expect("That question is out of date. Send /new or /resume to start again.")
		}
	}

	h.tg.Send(owner, "/settings")
	v := h.tg.Next(t)
	h.tg.Tap(owner, v.MessageID, v.Buttons()["👤 Accounts"])
	v = h.tg.Next(t)
	if !strings.Contains(v.Text, "default · ~/.claude\n") || !strings.Contains(v.Text, "own · ~/.claude-own\n") {
		t.Fatalf("%s", v.Text)
	}
	h.tg.Tap(owner, v.MessageID, v.Buttons()["✍️ own"])
	h.expectPrefix(owner, "✍️ Send a short name for ~/.claude-own, now own.")
	h.tg.Send(owner, "work")
	h.expect("Another account is called work already.")
	h.tg.Tap(owner, v.MessageID, v.Buttons()["✍️ own"])
	h.tg.Next(t)
	h.tg.Send(owner, "personal")
	if v = h.tg.Next(t); !strings.Contains(v.Text, "personal · ~/.claude-own\n") {
		t.Fatalf("%s", v.Text)
	}
}
