package screen

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Plain drops the styling `tmux capture-pane -e` adds.
func Plain(text string) string {
	all, _ := split(text)
	return strings.Join(all, "\n")
}

// split reads a styled capture into lines of text: all of it, and the same
// lines without what is drawn dim. Claude Code draws the prompt it suggests
// dim, in the prompt box, where it would pass for text the owner typed.
func split(text string) (all, bright []string) {
	var a, b strings.Builder
	dim := false // tmux carries the style over from one line to the next
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '\n':
			all, bright = append(all, a.String()), append(bright, b.String())
			a.Reset()
			b.Reset()
			i++
		case c == 0x1b:
			n, params, sgr := escape(text[i:])
			if sgr {
				dim = dimAfter(dim, params)
			}
			i += n
		default:
			_, n := utf8.DecodeRuneInString(text[i:])
			a.WriteString(text[i : i+n])
			if !dim {
				b.WriteString(text[i : i+n])
			}
			i += n
		}
	}
	return append(all, a.String()), append(bright, b.String())
}

// escape measures the escape sequence s starts with. sgr is set for one that
// changes the style; params are its numbers.
func escape(s string) (n int, params string, sgr bool) {
	if len(s) < 2 {
		return len(s), "", false
	}
	switch s[1] {
	case '[':
		for i := 2; i < len(s); i++ {
			if s[i] >= 0x40 && s[i] <= 0x7e {
				return i + 1, s[2:i], s[i] == 'm'
			}
		}
		return len(s), "", false
	case ']': // a hyperlink; it ends in BEL or ESC \
		for i := 2; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1, "", false
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2, "", false
			}
		}
		return len(s), "", false
	case '(', ')': // a character set
		return min(3, len(s)), "", false
	}
	return 2, "", false
}

// dimAfter is whether text is dim after a style change.
func dimAfter(dim bool, params string) bool {
	p := strings.Split(params, ";")
	for i := 0; i < len(p); i++ {
		if strings.Contains(p[i], ":") {
			continue // 4:3, or a colour as 38:2::R:G:B
		}
		switch n, _ := strconv.Atoi(p[i]); n {
		case 0, 22:
			dim = false
		case 2:
			dim = true
		case 38, 48, 58: // a colour: 38;5;N or 38;2;R;G;B
			if i+1 < len(p) && p[i+1] == "5" {
				i += 2
			} else if i+1 < len(p) && p[i+1] == "2" {
				i += 4
			}
		}
	}
	return dim
}
