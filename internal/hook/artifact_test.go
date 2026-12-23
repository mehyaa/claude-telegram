package hook

import (
	"encoding/json"
	"testing"

	"github.com/mehyaa/claude-telegram/internal/ipc"
)

// The results are recorded, with other names and IDs.
func TestArtifactOf(t *testing.T) {
	const url = "https://claude.ai/artifact/AbCdEf12345"
	for name, c := range map[string]struct {
		tool, input, result string
		want                *ipc.Artifact
	}{
		"first publish": {"Artifact", `{"file_path":"/x/home.html","icon":"map"}`,
			`{"url":"` + url + `","path":"/x/home.html","artifact_id":"a","title":"Home","updated":false,"owned":true,"seq":1,"version":"1-a"}`,
			&ipc.Artifact{URL: url, Title: "Home", New: true}},
		"from a type": {"Artifact", `{"action":"publish","title":"Plan","type_url":"https://claude.ai/artifact/Type"}`,
			`{"created_from_type":true,"url":"` + url + `","title":"Plan","version":"1-a"}`,
			&ipc.Artifact{URL: url, Title: "Plan", New: true}},
		"update": {"Artifact", `{"file_path":"/x/home.html","url":"` + url + `"}`,
			`{"url":"` + url + `","title":"Home","updated":true,"version":"2-b"}`,
			&ipc.Artifact{URL: url, Title: "Home"}},
		// Publishing the same file again updates it, without naming it.
		"update by path": {"Artifact", `{"file_path":"/x/home.html"}`,
			`{"url":"` + url + `","title":"Home","updated":true,"version":"2-b"}`,
			&ipc.Artifact{URL: url, Title: "Home"}},
		"failed":     {"Artifact", `{"file_path":"/x/home.html"}`, `"files: \"/x\" is outside the session's working directories"`, nil},
		"list":       {"Artifact", `{"action":"list"}`, `{"artifacts":[{"url":"` + url + `"}],"total":1}`, nil},
		"read":       {"Artifact", `{"action":"read","url":"` + url + `"}`, `{"file_read":{}}`, nil},
		"other tool": {"ArtifactData", `{"url":"` + url + `"}`, `{"url":"` + url + `"}`, nil},
		"MCP publish": {"mcp__claude-artifacts__publish_version", `{"title":"Home","content":"<!DOCTYPE html>"}`,
			`[{"type":"text","text":"{\"slug\":\"s\",\"version\":\"1-a\",\"url\":\"` + url + `\"}"}]`,
			&ipc.Artifact{URL: url, Title: "Home", New: true}},
		"MCP update": {"mcp__claude-artifacts__edit_version", `{"slug":"s","base_version":"1-a"}`,
			`{"content":[{"type":"text","text":"{\"url\":\"` + url + `\",\"title\":\"Home\"}"}]}`,
			&ipc.Artifact{URL: url, Title: "Home"}},
		"another site": {"mcp__claude-artifacts__publish_version", `{"title":"Home"}`,
			`[{"type":"text","text":"{\"url\":\"https://claude.ai.example.com/artifact/x\"}"}]`, nil},
	} {
		got := artifactOf(c.tool, json.RawMessage(c.input), json.RawMessage(c.result))
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	for _, u := range []string{"", "http://claude.ai/artifact/x", url + "?x=1", "https://claude.ai/login", "see " + url} {
		if ArtifactURL(u) {
			t.Errorf("%q passes", u)
		}
	}
}
