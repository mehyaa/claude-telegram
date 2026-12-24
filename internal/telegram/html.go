package telegram

import (
	"strings"
	"unicode/utf8"
)

// htmlToken cuts the first tag, entity or character off HTML. size is what
// Telegram counts for it, in UTF-16 units: tags are free, an entity is the
// character it stands for.
func htmlToken(s string) (tok string, size int) {
	switch s[0] {
	case '<':
		if i := strings.IndexByte(s, '>'); i > 0 {
			return s[:i+1], 0
		}
	case '&':
		if i := strings.IndexByte(s, ';'); i > 0 && i < 10 {
			return s[:i+1], 1
		}
	}
	r, n := utf8.DecodeRuneInString(s)
	if r >= 0x10000 {
		return s[:n], 2
	}
	return s[:n], 1
}

// HTMLSize is the length of an HTML message as Telegram counts it.
func HTMLSize(s string) int {
	total := 0
	for s != "" {
		tok, n := htmlToken(s)
		total += n
		s = s[len(tok):]
	}
	return total
}

// clipHTML shortens an HTML message to at most n units, ending in "…" when it
// cuts. It closes the tags that are open there: Telegram refuses a message
// with an open tag.
func clipHTML(s string, n int) string {
	if HTMLSize(s) <= n {
		return s
	}
	var b strings.Builder
	var open []string
	used := 0
	for s != "" {
		tok, size := htmlToken(s)
		if used+size > n-1 {
			break
		}
		if size == 0 {
			if strings.HasPrefix(tok, "</") {
				if len(open) > 0 {
					open = open[:len(open)-1]
				}
			} else {
				name, _, _ := strings.Cut(strings.Trim(tok, "<>"), " ")
				open = append(open, name)
			}
		}
		used += size
		b.WriteString(tok)
		s = s[len(tok):]
	}
	b.WriteString("…")
	for i := len(open) - 1; i >= 0; i-- {
		b.WriteString("</" + open[i] + ">")
	}
	return b.String()
}
