package launch

import (
	"maps"
	"slices"
	"strings"
)

// Script is the login-shell command tmux runs (Q72). A new session uses
// --name and never --resume. A resumed session uses --resume and never --name.
// with is the environment to run it in, from With.
func Script(with, resumeID, name, prompt string) string {
	if resumeID != "" {
		return "exec " + with + "claude --resume " + quote(resumeID)
	}
	s := "exec " + with + "claude --name " + quote(name)
	if prompt != "" {
		s += " " + quote(prompt)
	}
	return s
}

// With puts env before a command, without the variables in unset. The login
// shell and the tmux server may have set those for another account.
func With(unset []string, env map[string]string) string {
	s := "env "
	for _, k := range unset {
		if _, ok := env[k]; !ok {
			s += "-u " + k + " "
		}
	}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		s += k + "=" + quote(env[k]) + " "
	}
	return s
}

// Command is `tmux new-session` on the default server (Q72). It prints the
// new pane and the server's socket.
func Command(shell, session, window, dir, script string) []string {
	if shell == "" {
		shell = "/bin/bash"
	}
	window = strings.ReplaceAll(window, "\n", " ")
	return []string{"new-session", "-d", "-s", session, "-n", window, "-c", dir, "-P", "-F", "#{pane_id} #{socket_path}", "--", shell, "-lic", script}
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
