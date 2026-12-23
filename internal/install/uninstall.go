package install

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/mehyaa/claude-telegram/internal/accounts"
)

func (r *runner) undoShell() error {
	r.step("Stop sourcing the tmux wrapper from " + r.p.Bashrc)
	mark := `claude-tmux.bash"  # ctg`
	if b, err := os.ReadFile(r.p.Bashrc); err == nil && strings.Contains(string(b), mark) {
		var kept []string
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, mark) {
				continue
			}
			kept = append(kept, line)
		}
		// Split drops a trailing newline's empty last element; write the
		// kept lines joined, and restore a trailing newline if the file had one.
		out := strings.Join(kept, "\n")
		if strings.HasSuffix(string(b), "\n") && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		if err := writeAtomic(r.p.Bashrc, []byte(out), fileMode(r.p.Bashrc)); err != nil {
			return err
		}
		r.info("removed from " + r.p.Bashrc + "; open shells keep the wrapper until they exit")
	} else {
		r.info("not in " + r.p.Bashrc)
	}
	os.Remove(r.p.WrapperFile())
	return nil
}

func (r *runner) undoMCP() error {
	r.step("Remove the ctg MCP server")
	if err := need("claude"); err != nil {
		r.info("claude isn't installed")
		return nil
	}
	return r.eachConfig(func(folder accounts.Folder, claude func(...string) *exec.Cmd) error {
		if claude("mcp", "get", "ctg").Run() != nil {
			r.info("not in " + folder.Path)
			return nil
		}
		if out, err := claude("mcp", "remove", "--scope", "user", "ctg").CombinedOutput(); err != nil {
			return fmt.Errorf("claude mcp remove: %v\n%s", err, out)
		}
		r.info("removed from " + folder.Path)
		return nil
	})
}

func (r *runner) undoHooks() error {
	r.step("Remove ctg's hooks from Claude Code's settings")
	files, _ := r.settingsFiles()
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil || !HooksPresent(b) {
			r.info("not in " + path)
			continue
		}
		stripped, err := removeHooks(b)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		mode := fileMode(path)
		if err := r.backup(path, mode); err != nil {
			return err
		}
		if err := writeAtomic(path, stripped, mode); err != nil {
			return err
		}
		r.info("removed from " + path)
	}
	return nil
}

func (r *runner) undoService() error {
	r.step("Stop and remove the ctg service")
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", "--user", "disable", "--now", "ctg").Run()
		os.Remove(r.p.UnitFile())
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		r.info("stopped and removed")
	}
	return nil
}

func (r *runner) undoConfig() error {
	r.step("Delete the token, the paired chat and ctg's state")
	if !r.confirm("Delete " + r.p.ConfigDir + " and " + r.p.StateDir + " (the audit log too)?") {
		r.info("kept")
		return nil
	}
	os.RemoveAll(r.p.ConfigDir)
	os.RemoveAll(r.p.StateDir)
	r.info("deleted")
	return nil
}

func (r *runner) undoBinary() error {
	r.step("Delete " + r.p.Bin)
	os.Remove(r.p.Bin)
	r.info("deleted")
	return nil
}
