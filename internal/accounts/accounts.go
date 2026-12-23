// Package accounts finds the owner's Claude Code config folders. Claude Code
// keeps an account's settings, sign-in and history in ~/.claude, or in the
// folder CLAUDE_CONFIG_DIR names, so an owner with several accounts has
// several folders. Parts of them can be shared through symlinks.
package accounts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const EnvVar = "CLAUDE_CONFIG_DIR"

// Folder is one config folder.
type Folder struct {
	Path string
	home string // set for ~/.claude, which Claude Code uses without EnvVar
}

// Find returns ~/.claude, every ~/.claude-* that Claude Code has used, and
// the folders in more, such as the value of CLAUDE_CONFIG_DIR. ~/.claude is
// left out when it doesn't exist and there is another.
func Find(home string, more ...string) []Folder {
	var out []Folder
	add := func(f Folder) {
		if !slices.ContainsFunc(out, func(o Folder) bool { return o.Path == f.Path }) {
			out = append(out, f)
		}
	}
	def := Folder{Path: filepath.Join(home, ".claude"), home: home}
	if isDir(def.Path) {
		add(def)
	}
	near, _ := filepath.Glob(filepath.Join(globEscape(home), ".claude-*"))
	for _, p := range near {
		// A folder others only link to, or a backup, has no such file.
		if f := (Folder{Path: p}); isFile(f.Config()) {
			add(f)
		}
	}
	for _, p := range more {
		if p != "" {
			add(Folder{Path: filepath.Clean(p)})
		}
	}
	if len(out) == 0 {
		add(def)
	}
	return out
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// Default says whether this is ~/.claude, used without CLAUDE_CONFIG_DIR.
func (f Folder) Default() bool { return f.home != "" }

// Settings is the user settings file, where hooks go.
func (f Folder) Settings() string { return filepath.Join(f.Path, "settings.json") }

// Config is the file with the account and the user's MCP servers.
func (f Folder) Config() string {
	if f.Default() {
		return filepath.Join(f.home, ".claude.json")
	}
	return filepath.Join(f.Path, ".claude.json")
}

// Env is environ, changed so that claude uses this folder.
func (f Folder) Env(environ []string) []string {
	out := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool { return strings.HasPrefix(kv, EnvVar+"=") })
	if f.Default() {
		return out
	}
	return append(out, EnvVar+"="+f.Path)
}

// Target is where path leads: a file shared through a symlink is written
// there, so the link stays. A path that doesn't exist is its own target.
func Target(path string) string {
	if t, err := filepath.EvalSymlinks(path); err == nil {
		return t
	}
	return path
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}
