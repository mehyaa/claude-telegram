package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/mehyaa/claude-telegram/contrib"
	"github.com/mehyaa/claude-telegram/internal/config"
)

// Each config folder has its own line, which says what it is missing. The
// installer writes the path of the binary, so that may differ.
func TestInstallLines(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	write := func(name string, b []byte) {
		t.Helper()
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hooks := bytes.ReplaceAll(contrib.Hooks, []byte("$HOME/.local/bin/ctg"), []byte("/home/user/.local/bin/ctg"))
	mcp := []byte(`{"mcpServers":{"ctg":{}}}`)
	write(".claude/settings.json", hooks)
	write(".claude.json", mcp)
	write(".claude-a/settings.json", []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/old/path/ctg hook Stop"}]}]}}`))
	write(".claude-a/.claude.json", mcp)
	write(".claude-b/.claude.json", []byte(`{"mcpServers":{"other":{}},"projects":{"ctg":{}}}`))
	write(".claude-shared/settings.json", hooks)
	write("own/settings.json", hooks)
	state := filepath.Join(dir, "state")
	os.MkdirAll(state, 0o755)
	os.WriteFile(filepath.Join(state, "installed.json"), []byte(`{"folders":["`+home+`/own"]}`), 0o644)

	d := &Daemon{cfg: Config{Home: home, Paths: config.Paths{StateDir: state}}}
	want := `~/.claude: hooks current, mcp installed
~/.claude-a: hooks out of date, mcp installed
~/.claude-b: hooks not installed, mcp not installed
~/own: hooks current, mcp not installed
service: not installed
shell: not installed
`
	if got := d.installLines(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
