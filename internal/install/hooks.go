package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/mehyaa/claude-telegram/contrib"
)

// ctgHook matches a command that runs `ctg hook`, quoted or not, so an old
// install at another path is still recognised as ours.
var ctgHook = regexp.MustCompile(`ctg"? hook `)

func mergeHooks(current, ours []byte, bin string) ([]byte, error) {
	ours = bytes.ReplaceAll(ours, []byte("$HOME/.local/bin/ctg"), []byte(bin))
	cur, err := decodeObject(current)
	if err != nil {
		return nil, err
	}
	var ourFile struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if err := json.Unmarshal(ours, &ourFile); err != nil {
		return nil, fmt.Errorf("embedded hooks.json: %w", err)
	}
	hooks, _ := cur["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for ev, ourEntries := range ourFile.Hooks {
		var kept []any
		if existing, ok := hooks[ev].([]any); ok {
			for _, e := range existing {
				if !isCTGEntry(e) {
					kept = append(kept, e)
				}
			}
		}
		for _, e := range ourEntries {
			kept = append(kept, e)
		}
		hooks[ev] = kept
	}
	cur["hooks"] = hooks
	return marshalJSON(cur)
}

func removeHooks(current []byte) ([]byte, error) {
	cur, err := decodeObject(current)
	if err != nil {
		return nil, err
	}
	hooks, ok := cur["hooks"].(map[string]any)
	if !ok {
		return marshalJSON(cur)
	}
	for ev, v := range hooks {
		entries, _ := v.([]any)
		var kept []any
		for _, e := range entries {
			if !isCTGEntry(e) {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			delete(hooks, ev)
		} else {
			hooks[ev] = kept
		}
	}
	if len(hooks) == 0 {
		delete(cur, "hooks")
	} else {
		cur["hooks"] = hooks
	}
	return marshalJSON(cur)
}

// HooksPresent reports whether a Claude Code settings file contains a ctg
// hook. It reads the decoded command, so a quoted binary path still counts.
func HooksPresent(settings []byte) bool {
	cur, err := decodeObject(settings)
	if err != nil {
		return false
	}
	hooks, _ := cur["hooks"].(map[string]any)
	for _, v := range hooks {
		entries, _ := v.([]any)
		for _, e := range entries {
			if isCTGEntry(e) {
				return true
			}
		}
	}
	return false
}

// HooksState compares the ctg hooks in a settings file with the ones this
// ctg would install: "current", "out of date" or "not installed".
func HooksState(settings []byte) string {
	if !HooksPresent(settings) {
		return "not installed"
	}
	if a, b := ctgEntries(settings), ctgEntries(contrib.Hooks); a == b {
		return "current"
	}
	return "out of date"
}

// ctgEntries is the ctg hooks of a settings file, whatever path they run.
func ctgEntries(settings []byte) string {
	cur, _ := decodeObject(settings)
	hooks, _ := cur["hooks"].(map[string]any)
	ours := map[string][]any{}
	for ev, v := range hooks {
		entries, _ := v.([]any)
		for _, e := range entries {
			if !isCTGEntry(e) {
				continue
			}
			for _, h := range e.(map[string]any)["hooks"].([]any) {
				if hm, _ := h.(map[string]any); hm != nil {
					cmd, _ := hm["command"].(string)
					if at := ctgHook.FindStringIndex(cmd); at != nil {
						hm["command"] = "ctg hook " + cmd[at[1]:]
					}
				}
			}
			ours[ev] = append(ours[ev], e)
		}
	}
	b, _ := json.Marshal(ours) // map keys come out sorted
	return string(b)
}

func isCTGEntry(e any) bool {
	m, ok := e.(map[string]any)
	if !ok {
		return false
	}
	hooks, _ := m["hooks"].([]any)
	for _, h := range hooks {
		hm, _ := h.(map[string]any)
		cmd, _ := hm["command"].(string)
		if ctgHook.MatchString(cmd) {
			return true
		}
	}
	return false
}

func decodeObject(b []byte) (map[string]any, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return map[string]any{}, nil
	}
	var cur map[string]any
	if err := json.Unmarshal(b, &cur); err != nil {
		return nil, err
	}
	if cur == nil {
		cur = map[string]any{}
	}
	return cur, nil
}

func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
