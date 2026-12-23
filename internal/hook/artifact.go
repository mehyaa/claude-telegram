package hook

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/mehyaa/claude-telegram/internal/ipc"
)

var (
	// The tools that publish: the built-in one, and those of the artifacts MCP
	// server, whatever name it was added under.
	artifactToolRE = regexp.MustCompile(`^(?:Artifact|mcp__[\w-]*(?i:artifacts)[\w-]*__(?:publish_version|publish_files|edit_version|create_from_type))$`)
	artifactURLRE  = regexp.MustCompile(`https://claude\.ai/(?:code/)?artifacts?/[A-Za-z0-9_-]+`)
)

// ArtifactURL reports whether u is an artifact's address on claude.ai and
// nothing else, so a button can open it.
func ArtifactURL(u string) bool { return artifactURLRE.FindString(u) == u && u != "" }

// artifactOf reads a publish from a tool's input and result. It is nil for the
// tool's other actions, and when nothing was published.
func artifactOf(tool string, input, response json.RawMessage) *ipc.Artifact {
	if !artifactToolRE.MatchString(tool) {
		return nil
	}
	var in struct {
		Action string `json:"action"`
		Slug   string `json:"slug"`
		URL    string `json:"url"`
		Title  string `json:"title"`
	}
	json.Unmarshal(input, &in)
	if tool == "Artifact" && in.Action != "" && in.Action != "publish" {
		return nil
	}
	type result struct {
		URL     string `json:"url"`
		Title   string `json:"title"`
		Version string `json:"version"`
		Updated *bool  `json:"updated"`
	}
	var r result
	if json.Unmarshal(response, &r) != nil || r.URL == "" {
		// An MCP tool's result is text blocks, with JSON in the text.
		for _, t := range texts(response) {
			if start := strings.IndexByte(t, '{'); start >= 0 {
				json.NewDecoder(strings.NewReader(t[start:])).Decode(&r)
			}
			if r.URL == "" && strings.Contains(strings.ToLower(t), "publish") {
				r.URL = artifactURLRE.FindString(t)
			}
			if r.URL != "" {
				break
			}
		}
	}
	if !ArtifactURL(r.URL) {
		return nil
	}
	a := &ipc.Artifact{URL: r.URL, Title: clip(strings.TrimSpace(r.Title), 200), New: in.Slug == "" && in.URL == ""}
	if a.Title == "" {
		a.Title = clip(strings.TrimSpace(in.Title), 200)
	}
	if r.Updated != nil {
		a.New = !*r.Updated
	}
	return a
}

// texts are the strings in a tool result: the whole of it, or its text blocks.
func texts(raw json.RawMessage) []string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}
	}
	type block struct {
		Text string `json:"text"`
	}
	var bs []block
	if json.Unmarshal(raw, &bs) != nil {
		var o struct {
			Content []block `json:"content"`
		}
		json.Unmarshal(raw, &o)
		bs = o.Content
	}
	var out []string
	for _, b := range bs {
		out = append(out, b.Text)
	}
	return out
}
