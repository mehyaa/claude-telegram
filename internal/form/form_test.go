package form

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const setup = `{"type":"object","properties":{
	"zone":{"type":"string","title":"Zone","minLength":2,"maxLength":5},
	"port":{"type":"integer","minimum":1,"maximum":65535,"default":443},
	"rate":{"type":"number"},
	"tls":{"type":"boolean","default":true},
	"size":{"type":"string","enum":["s","l"],"enumNames":["Small","Large"]},
	"color":{"type":"string","oneOf":[{"const":"r","title":"Red"},{"const":"g","title":"Green"}],"default":"x"},
	"tags":{"type":"array","minItems":1,"maxItems":2,"items":{"type":"string","enum":["a","b","c"]},"default":["a"]},
	"days":{"type":"array","items":{"anyOf":[{"const":"1","title":"Monday"}]}},
	"mail":{"type":"string","format":"email"},"site":{"type":"string","format":"uri"},
	"day":{"type":"string","format":"date"},"at":{"type":"string","format":"date-time"},
	"code":{"type":"string","pattern":"^[a-z]+$"}},
	"required":["zone","size"]}`

func fields(t *testing.T) map[string]*Field {
	t.Helper()
	fs, err := Parse(json.RawMessage(setup))
	if err != nil {
		t.Fatal(err)
	}
	out, order := map[string]*Field{}, ""
	for i := range fs {
		out[fs[i].Name] = &fs[i]
		order += fs[i].Name + " "
	}
	if order != "zone port rate tls size color tags days mail site day at code " {
		t.Fatalf("order: %s", order)
	}
	return out
}

func TestParse(t *testing.T) {
	f := fields(t)
	if f["port"].Default != int64(443) || f["tls"].Default != true || !reflect.DeepEqual(f["tags"].Default, []string{"a"}) {
		t.Errorf("defaults: %v %v %v", f["port"].Default, f["tls"].Default, f["tags"].Default)
	}
	if f["color"].Default != nil {
		t.Errorf("a default that is no option: %v", f["color"].Default)
	}
	if !f["zone"].Required || f["port"].Required || f["zone"].Label != "Zone" || f["port"].Label != "port" {
		t.Error("required or labels")
	}
	if f["size"].Show("l") != "Large" || f["days"].Show([]string{"1"}) != "Monday" || f["tls"].Show(false) != "no" {
		t.Error("shown values")
	}
}

func TestTake(t *testing.T) {
	f := fields(t)
	for _, c := range []struct {
		field, text string
		want        any
		err         string
	}{
		{"zone", "eu", "eu", ""}, {"zone", "e", nil, "2 to 5 characters"}, {"zone", "europe", nil, "2 to 5 characters"},
		{"zone", "çşğüö", "çşğüö", ""},
		{"port", " 80 ", int64(80), ""}, {"port", "0", nil, "1 to 65535"}, {"port", "8.5", nil, "whole number"}, {"port", "abc", nil, "isn't a number"},
		{"rate", "0.25", 0.25, ""}, {"rate", "NaN", nil, "isn't a number"},
		{"size", "large", "l", ""}, {"size", "huge", nil, "isn't one of the choices"}, {"color", "g", "g", ""},
		{"mail", "a@example.com", "a@example.com", ""}, {"mail", "A <a@example.com>", nil, "an email address"},
		{"site", "https://example.com", "https://example.com", ""}, {"site", "example", nil, "a full address"},
		{"day", "2026-02-28", "2026-02-28", ""}, {"day", "2026-02-30", nil, "a date"},
		{"at", "2026-02-28T10:00:00+03:00", "2026-02-28T10:00:00+03:00", ""}, {"at", "10:00", nil, "a time"},
		{"code", "abc", "abc", ""}, {"code", "a1", nil, "must match"},
	} {
		got, err := f[c.field].Take(c.text)
		if c.err == "" && (err != nil || got != c.want) || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s = %q: %v, %v; want %v, %q", c.field, c.text, got, err, c.want, c.err)
		}
	}
}

func TestMissing(t *testing.T) {
	fs, _ := Parse(json.RawMessage(setup))
	for want, vals := range map[string]map[string]any{
		"Zone is required":          {"size": "s"},
		"size is required":          {"zone": "eu"},
		"tags: pick 1 to 2 of them": {"zone": "eu", "size": "s", "tags": []string{"a", "b", "c"}},
		"":                          {"zone": "eu", "size": "s"},
	} {
		if got := Missing(fs, vals); got != want {
			t.Errorf("%v: %q, want %q", vals, got, want)
		}
	}
}

func TestNotForAChat(t *testing.T) {
	prop := func(name, p string) string { return `{"type":"object","properties":{"` + name + `":` + p + `}}` }
	for raw, want := range map[string]string{
		prop("password", `{"type":"string"}`):              "secret",
		prop("x", `{"type":"string","title":"API key"}`):   "secret",
		prop("accessToken", `{"type":"string"}`):           "secret",
		prop("github_token", `{"type":"string"}`):          "secret",
		prop("x", `{"type":"string","format":"password"}`): "secret",
		prop("x", `{"type":"object"}`):                     "doesn't know",
		prop("x", `{"type":["string","null"]}`):            "doesn't know",
		prop("x", `{"type":"string","pattern":"(?=a)"}`):   "can't check",
		`[]`: "can't read", `{"properties":[]}`: "can't read",
	} {
		if _, err := Parse(json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	for _, name := range []string{"shipping", "tokenizer", "description", "pinned"} {
		if _, err := Parse(json.RawMessage(prop(name, `{"type":"string"}`))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLink(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com/login?x=1": "",
		"http://localhost:8123/cb":      "is on the workstation",
		"http://127.0.0.1/cb":           "is on the workstation",
		"https://build/cb":              "is on the workstation",
		"https://example.com/auth?redirect_uri=http%3A%2F%2Flocalhost%3A8123%2Fcallback": "returns to the workstation",
		"https://user:pw@example.com/": "has a sign-in in it",
		"file:///etc/passwd":           "isn't a web address",
		"javascript:alert(1)":          "isn't a web address",
	} {
		can, note := Link(raw)
		if can != (want == "") || !strings.Contains(note, want) {
			t.Errorf("%s: %v %q, want %q", raw, can, note, want)
		}
	}
}
