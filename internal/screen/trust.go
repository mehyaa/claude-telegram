package screen

import (
	"slices"
	"strings"
)

// Trust is the question Claude Code asks in a folder it doesn't trust yet,
// before any hook runs. The layout is the one of 2.1.356.
type Trust struct {
	Folder string // what would be trusted: the folder, or the repository it is in
	Yes    bool   // whether the cursor is on the answer that trusts it
}

// parseTrust wants the whole question at the bottom of the screen, to the
// letter: an answer trusts the folder for good.
func parseTrust(lines []string) *Trust {
	lines = slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return l == "" })
	top := lastIndex(lines, 0, isTopRule)
	if top < 0 {
		return nil
	}
	lines = lines[top+1:]
	n := len(lines)
	if n < 6 || lines[n-1] != " enter to confirm · esc to cancel" || !strings.HasPrefix(lines[n-4], " Files here can run code without asking.") {
		return nil
	}
	what := ""
	switch lines[0] {
	case " Trust this folder?":
		what = "folder"
	case " Trust this repository?":
		what = "repository"
	}
	t := &Trust{}
	switch no, yes := lines[n-3], lines[n-2]; {
	case what == "":
		return nil
	case no == " ❯ No, exit" && yes == "   Yes, I trust this "+what:
	case no == "   No, exit" && yes == " ❯ Yes, I trust this "+what:
		t.Yes = true
	default:
		return nil
	}
	for _, l := range lines[1 : n-4] { // a long path is wrapped, with a bar before each line
		t.Folder += strings.TrimPrefix(strings.TrimPrefix(l, " "), "│ ")
	}
	if !strings.HasPrefix(t.Folder, "/") {
		return nil
	}
	return t
}
