package install

import (
	"os"
	"path/filepath"

	"github.com/mehyaa/claude-telegram/internal/accounts"
)

// Paths is where install writes, matching the old scripts/lib.sh layout.
type Paths struct {
	Home      string
	BinDir    string
	Bin       string
	ConfigDir string
	StateDir  string
	ShareDir  string
	UnitDir   string
	Folders   []accounts.Folder // Claude Code's config folders
	Bashrc    string
	EnvFile   string
}

// Resolve returns the install paths for the current user. CTG_BIN_DIR,
// CTG_BASHRC and CTG_ENV_FILE override the defaults, for tests and for an
// unusual layout. CLAUDE_CONFIG_DIR adds a config folder.
func Resolve() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	binDir := os.Getenv("CTG_BIN_DIR")
	if binDir == "" {
		binDir = filepath.Join(home, ".local", "bin")
	}
	bashrc := os.Getenv("CTG_BASHRC")
	if bashrc == "" {
		bashrc = filepath.Join(home, ".bashrc")
	}
	env := os.Getenv("CTG_ENV_FILE")
	if env == "" {
		env = ".env"
	}
	p := Paths{
		Home:      home,
		BinDir:    binDir,
		Bin:       filepath.Join(binDir, "ctg"),
		ConfigDir: filepath.Join(cfg, "claude-telegram"),
		StateDir:  filepath.Join(state, "claude-telegram"),
		ShareDir:  filepath.Join(data, "claude-telegram"),
		UnitDir:   filepath.Join(cfg, "systemd", "user"),
		Bashrc:    bashrc,
		EnvFile:   env,
	}
	p.Folders = Folders(home, p.InstalledFile(), os.Getenv(accounts.EnvVar))
	return p, nil
}

// Folders finds the config folders, with those an earlier install recorded
// because their names don't show that they are one.
func Folders(home, installedFile string, more ...string) []accounts.Folder {
	return accounts.Find(home, append(readInstalled(installedFile).Folders, more...)...)
}

func (p Paths) TokenFile() string     { return filepath.Join(p.ConfigDir, "token") }
func (p Paths) ChatFile() string      { return filepath.Join(p.ConfigDir, "chat_id") }
func (p Paths) InstalledFile() string { return filepath.Join(p.StateDir, "installed.json") }
func (p Paths) UnitFile() string      { return filepath.Join(p.UnitDir, "ctg.service") }
func (p Paths) WrapperFile() string   { return filepath.Join(p.ShareDir, "claude-tmux.bash") }
func (p Paths) PairLog() string       { return filepath.Join(p.StateDir, "pair.log") }
