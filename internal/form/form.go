// Package form reads the form an MCP server asks to have filled in, and
// checks values against its schema. Claude Code passes a hook's answer on
// unchecked, so nobody else does.
package form

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Request is an Elicitation hook's input.
type Request struct {
	Server  string          `json:"server"`
	Message string          `json:"message"`
	Mode    string          `json:"mode,omitempty"` // "form" or "url"
	URL     string          `json:"url,omitempty"`
	ID      string          `json:"id,omitempty"` // of a link; forms have none
	Schema  json.RawMessage `json:"schema,omitempty"`
}

const (
	Text    = "text"
	Number  = "number"
	Integer = "integer"
	Bool    = "bool"
	One     = "one"  // one of Options
	Many    = "many" // any of Options
)

type Option struct{ Value, Label string }

type Field struct {
	Name, Label, Help string
	Kind              string
	Required          bool
	Options           []Option
	Default           any

	format           string
	pattern          *regexp.Regexp
	min, max         *float64 // of a number
	minLen, maxLen   *int     // of a text
	minPick, maxPick *int     // of a choice of several
}

type schema struct {
	Type        string          `json:"type"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Format      string          `json:"format"`
	Pattern     string          `json:"pattern"`
	Default     any             `json:"default"`
	Enum        []string        `json:"enum"`
	EnumNames   []string        `json:"enumNames"`
	OneOf       []titled        `json:"oneOf"`
	AnyOf       []titled        `json:"anyOf"`
	Minimum     *float64        `json:"minimum"`
	Maximum     *float64        `json:"maximum"`
	MinLength   *int            `json:"minLength"`
	MaxLength   *int            `json:"maxLength"`
	MinItems    *int            `json:"minItems"`
	MaxItems    *int            `json:"maxItems"`
	Items       *schema         `json:"items"`
	Required    []string        `json:"required"`
	Properties  json.RawMessage `json:"properties"`
}

type titled struct {
	Const string `json:"const"`
	Title string `json:"title"`
}

const maxFields = 20

// secretRE finds fields that ask for a secret, which must not go through a
// chat. A server isn't allowed to ask for one in a form, but can.
var secretRE = regexp.MustCompile(`(?i)pass[ _-]?(?:word|phrase|code)|secret|credential|api[ _-]?key|(?:private|access)[ _-]?key|(?:^|[^a-z])(?:token|pin|otp|cvv|cvc)(?:$|[^a-z])|card[ _-]?number`)

// Parse reads the fields in the order the server gave them. An error says why
// the form can't be filled in from a chat.
func Parse(raw json.RawMessage) ([]Field, error) {
	var top schema
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, errors.New("ctg can't read the form")
	}
	names, props, err := ordered(top.Properties)
	if err != nil {
		return nil, errors.New("ctg can't read the form")
	}
	if len(names) > maxFields {
		return nil, fmt.Errorf("it has %d fields", len(names))
	}
	var out []Field
	for _, n := range names {
		var p schema
		if json.Unmarshal(props[n], &p) != nil {
			return nil, fmt.Errorf("ctg doesn't know the kind of field %q is", n)
		}
		f := Field{
			Name: n, Label: p.Title, Help: p.Description, Required: slices.Contains(top.Required, n), Default: p.Default,
			format: p.Format, min: p.Minimum, max: p.Maximum, minLen: p.MinLength, maxLen: p.MaxLength, minPick: p.MinItems, maxPick: p.MaxItems,
		}
		if f.Label == "" {
			f.Label = n
		}
		if secretRE.MatchString(spaced(n)) || secretRE.MatchString(p.Title) || p.Format == "password" {
			return nil, fmt.Errorf("it asks for a secret (%s), which shouldn't go through Telegram", f.Label)
		}
		switch {
		case p.Type == "string" && len(p.options()) > 0:
			f.Kind, f.Options = One, p.options()
		case p.Type == "string":
			f.Kind = Text
			if p.Pattern != "" {
				if f.pattern, err = regexp.Compile(p.Pattern); err != nil {
					return nil, fmt.Errorf("ctg can't check field %q", n)
				}
			}
		case p.Type == "number", p.Type == "integer":
			f.Kind = p.Type
		case p.Type == "boolean":
			f.Kind = Bool
		case p.Type == "array" && p.Items != nil && len(p.Items.options()) > 0:
			f.Kind, f.Options = Many, p.Items.options()
		default:
			return nil, fmt.Errorf("ctg doesn't know the kind of field %q is", n)
		}
		if f.Default != nil {
			if f.Default, err = f.fromJSON(f.Default); err != nil {
				f.Default = nil // the server's own mistake; leave it unset
			}
		}
		out = append(out, f)
	}
	return out, nil
}

var camelRE = regexp.MustCompile(`([a-z])([A-Z])`)

// spaced splits a camelCase name, so accessToken is seen as two words.
func spaced(n string) string { return camelRE.ReplaceAllString(n, "$1 $2") }

func (p *schema) options() []Option {
	var out []Option
	for i, v := range p.Enum {
		o := Option{v, v}
		if len(p.EnumNames) == len(p.Enum) {
			o.Label = p.EnumNames[i]
		}
		out = append(out, o)
	}
	for _, t := range append(p.OneOf, p.AnyOf...) {
		if t.Title == "" {
			t.Title = t.Const
		}
		out = append(out, Option{t.Const, t.Title})
	}
	return out
}

// ordered reads an object's members, keeping their order.
func ordered(raw json.RawMessage) (names []string, vals map[string]json.RawMessage, err error) {
	vals = map[string]json.RawMessage{}
	if len(raw) == 0 {
		return nil, vals, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, errors.New("not an object")
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		n := k.(string)
		if _, twice := vals[n]; !twice {
			names = append(names, n)
		}
		vals[n] = v
	}
	return names, vals, nil
}

// fromJSON takes a default from the schema.
func (f *Field) fromJSON(v any) (any, error) {
	switch x := v.(type) {
	case string:
		if f.Kind == Text || f.Kind == One {
			return f.Take(x)
		}
	case float64:
		if f.Kind == Number || f.Kind == Integer {
			return f.Take(strconv.FormatFloat(x, 'f', -1, 64))
		}
	case bool:
		if f.Kind == Bool {
			return x, nil
		}
	case []any:
		var picks []string
		for _, e := range x {
			s, _ := e.(string)
			if f.option(s) < 0 {
				return nil, errors.New("not an option")
			}
			picks = append(picks, s)
		}
		if f.Kind == Many {
			return picks, nil
		}
	}
	return nil, errors.New("another type")
}

func (f *Field) option(value string) int {
	return slices.IndexFunc(f.Options, func(o Option) bool { return o.Value == value })
}

// Take turns typed text into the field's value, or says what is wrong with it.
func (f *Field) Take(text string) (any, error) {
	switch f.Kind {
	case Text:
		return text, f.checkText(text)
	case Number, Integer:
		n, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
			return nil, errors.New("that isn't a number")
		}
		if f.Kind == Integer && (n != math.Trunc(n) || math.Abs(n) > 1<<53) {
			return nil, errors.New("that isn't a whole number")
		}
		if f.min != nil && n < *f.min || f.max != nil && n > *f.max {
			return nil, errors.New("it must be " + f.Limits())
		}
		if f.Kind == Integer {
			return int64(n), nil
		}
		return n, nil
	case One:
		for _, o := range f.Options {
			if strings.EqualFold(o.Value, strings.TrimSpace(text)) || strings.EqualFold(o.Label, strings.TrimSpace(text)) {
				return o.Value, nil
			}
		}
		return nil, errors.New("that isn't one of the choices")
	}
	return nil, errors.New("use the buttons")
}

func (f *Field) checkText(text string) error {
	n := utf8.RuneCountInString(text)
	if f.minLen != nil && n < *f.minLen || f.maxLen != nil && n > *f.maxLen {
		return errors.New("it must be " + f.Limits())
	}
	if f.pattern != nil && !f.pattern.MatchString(text) {
		return fmt.Errorf("it must match %s", f.pattern)
	}
	bad := false
	switch f.format {
	case "email":
		a, err := mail.ParseAddress(text)
		bad = err != nil || a.Address != text
	case "uri":
		u, err := url.Parse(text)
		bad = err != nil || u.Scheme == ""
	case "date":
		_, err := time.Parse(time.DateOnly, text)
		bad = err != nil
	case "date-time":
		_, err := time.Parse(time.RFC3339, text)
		bad = err != nil
	}
	if bad {
		return errors.New("it must be " + formats[f.format])
	}
	return nil
}

var formats = map[string]string{
	"email": "an email address", "uri": "a full address, such as https://example.com",
	"date": "a date, such as 2026-01-31", "date-time": "a time, such as 2026-01-31T09:00:00Z",
}

// Limits says in words what the field accepts, or "".
func (f *Field) Limits() string {
	span := func(lo, hi, unit string) string {
		switch {
		case lo != "" && hi != "":
			return lo + " to " + hi + unit
		case lo != "":
			return "at least " + lo + unit
		case hi != "":
			return "at most " + hi + unit
		}
		return ""
	}
	num := func(p *float64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatFloat(*p, 'f', -1, 64)
	}
	count := func(p *int) string {
		if p == nil {
			return ""
		}
		return strconv.Itoa(*p)
	}
	switch f.Kind {
	case Text:
		if s := span(count(f.minLen), count(f.maxLen), " characters"); s != "" {
			return s
		}
		return formats[f.format]
	case Number, Integer:
		return span(num(f.min), num(f.max), "")
	case Many:
		return span(count(f.minPick), count(f.maxPick), " of them")
	}
	return ""
}

// Show is a value as the owner sees it.
func (f *Field) Show(v any) string {
	label := func(s string) string {
		if i := f.option(s); i >= 0 {
			return f.Options[i].Label
		}
		return s
	}
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case []string:
		var out []string
		for _, s := range x {
			out = append(out, label(s))
		}
		return strings.Join(out, ", ")
	case string:
		return label(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// Missing says what keeps the values from being sent, or "".
func Missing(fields []Field, vals map[string]any) string {
	for i := range fields {
		f := &fields[i]
		v, set := vals[f.Name]
		if !set {
			if f.Required {
				return f.Label + " is required"
			}
			continue
		}
		if picks, ok := v.([]string); ok {
			if f.minPick != nil && len(picks) < *f.minPick || f.maxPick != nil && len(picks) > *f.maxPick {
				return f.Label + ": pick " + f.Limits()
			}
		}
	}
	return ""
}

// Link looks at the address a server wants opened. can says whether a phone
// can open it, and note what the owner should know first.
func Link(raw string) (can bool, note string) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" {
		return false, "This isn't a web address, so open it at the workstation."
	}
	if u.User != nil {
		return false, "This address has a sign-in in it, so check it at the workstation."
	}
	if local(u.Hostname()) || !strings.Contains(u.Hostname(), ".") {
		return false, "This address is on the workstation, so it only opens there."
	}
	for _, vs := range u.Query() {
		for _, v := range vs {
			if back, err := url.Parse(v); err == nil && local(back.Hostname()) {
				return false, "It returns to the workstation when you finish, so open it there."
			}
		}
	}
	return true, ""
}

func local(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasPrefix(host, "127.") || host == "::1" || host == "0.0.0.0"
}
