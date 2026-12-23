package accounts

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestFind(t *testing.T) {
	home := filepath.Join(t.TempDir(), "a[b]")
	paths := func(more ...string) (out []string) {
		for _, f := range Find(home, more...) {
			rel, _ := filepath.Rel(home, f.Path)
			out = append(out, rel)
		}
		return out
	}
	os.MkdirAll(home, 0o700)
	if got := paths(""); !reflect.DeepEqual(got, []string{".claude"}) {
		t.Fatalf("empty home: %v", got)
	}
	if got := paths(filepath.Join(home, "own")); !reflect.DeepEqual(got, []string{"own"}) {
		t.Fatalf("without ~/.claude: %v", got)
	}
	for _, d := range []string{".claude", ".claude-work", ".claude-shared", ".claude-b"} {
		os.MkdirAll(filepath.Join(home, d), 0o700)
	}
	for _, f := range []string{".claude-work/.claude.json", ".claude-b/.claude.json", ".claude-shared/settings.json"} {
		os.WriteFile(filepath.Join(home, f), []byte("{}"), 0o600)
	}
	want := []string{".claude", ".claude-b", ".claude-work", "own"}
	if got := paths(filepath.Join(home, ".claude-work")+"/", filepath.Join(home, "own"), filepath.Join(home, ".claude")); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}

	fs := Find(home)
	if fs[0].Config() != filepath.Join(home, ".claude.json") || fs[1].Config() != filepath.Join(home, ".claude-b", ".claude.json") {
		t.Fatalf("%s %s", fs[0].Config(), fs[1].Config())
	}
	env := []string{"A=1", EnvVar + "=/x"}
	if got := fs[0].Env(env); !slices.Equal(got, []string{"A=1"}) {
		t.Fatalf("%v", got)
	}
	if got := fs[1].Env(env); !slices.Equal(got, []string{"A=1", EnvVar + "=" + fs[1].Path}) {
		t.Fatalf("%v", got)
	}
}
