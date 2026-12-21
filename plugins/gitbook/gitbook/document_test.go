package gitbook

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func convert(t *testing.T, document map[string]any) (string, []pageLink) {
	t.Helper()
	raw, err := json.Marshal(document)
	require.NoError(t, err)
	var n node
	require.NoError(t, json.Unmarshal(raw, &n))
	known := map[pageLink][2]string{
		{Space: "", Page: "p2"}:    {"Setup", "https://app.gitbook.com/s/sp1/setup"},
		{Space: "sp9", Page: "p9"}: {"Elsewhere", ""},
	}
	return markdown(&n, func(l pageLink) (string, string, bool) {
		v, ok := known[l]
		return v[0], v[1], ok
	})
}

func TestMarkdownBlocks(t *testing.T) {
	start := 3
	got, links := convert(t, doc(
		block("heading-2", text("Steps")),
		map[string]any{"object": "block", "type": "list-ordered", "data": map[string]any{"start": start}, "nodes": []any{
			block("list-item", block("paragraph", text("One")), block("paragraph", text("more"))),
			block("list-item", block("paragraph", text("Two"))),
		}},
		map[string]any{"object": "block", "type": "list-tasks", "data": map[string]any{}, "nodes": []any{
			map[string]any{"object": "block", "type": "list-item", "data": map[string]any{"checked": true}, "nodes": []any{block("paragraph", text("Done"))}},
			block("list-item", block("paragraph", text("Todo"))),
		}},
		map[string]any{"object": "block", "type": "hint", "data": map[string]any{"style": "warning"}, "nodes": []any{block("paragraph", text("Careful"))}},
		block("blockquote", block("paragraph", text("Quoted")), block("paragraph", text("twice"))),
		map[string]any{"object": "block", "type": "divider", "data": map[string]any{}},
		map[string]any{"object": "block", "type": "math", "data": map[string]any{"formula": "e=mc^2"}},
		map[string]any{"object": "block", "type": "expandable", "data": map[string]any{}, "fragments": []any{
			map[string]any{"object": "fragment", "fragment": "expandable-title", "nodes": []any{block("paragraph", text("More"))}},
			map[string]any{"object": "fragment", "fragment": "expandable-body", "nodes": []any{block("paragraph", text("Hidden text"))}},
		}},
		block("tabs", map[string]any{"object": "block", "type": "tabs-item", "data": map[string]any{"title": "Linux"}, "nodes": []any{block("paragraph", text("apt install"))}}),
		map[string]any{"object": "block", "type": "content-ref", "data": map[string]any{"ref": map[string]any{"kind": "page", "page": "p2"}}},
		block("stepper", block("stepper-step", block("paragraph", text("Inside a stepper")))),
		map[string]any{"object": "block", "type": "code", "data": map[string]any{"syntax": "md"}, "nodes": []any{block("code-line", text("```"))}},
	))
	assert.Equal(t, "## Steps\n\n3. One\n\n   more\n4. Two\n\n- [x] Done\n- [ ] Todo\n\n> **Warning:** Careful\n\n> Quoted\n>\n> twice\n\n---\n\n$$\ne=mc^2\n$$\n\n**More**\n\nHidden text\n\n**Linux**\n\napt install\n\n[Setup](https://app.gitbook.com/s/sp1/setup)\n\nInside a stepper\n\n````md\n```\n````\n", got)
	assert.Equal(t, []pageLink{{Page: "p2"}}, links)
}

func TestMarkdownInlines(t *testing.T) {
	got, links := convert(t, doc(block("paragraph",
		text("bold ", "bold"), text("code", "code"), text(" "), text("gone", "strikethrough"), text(" "),
		map[string]any{"object": "inline", "type": "emoji", "data": map[string]any{"code": "1f680"}},
		text(" "),
		map[string]any{"object": "inline", "type": "link", "data": map[string]any{"ref": map[string]any{"kind": "url", "url": "javascript:alert(1)"}}, "nodes": []any{text("bad")}},
		text(" "),
		map[string]any{"object": "inline", "type": "link", "data": map[string]any{"ref": map[string]any{"kind": "url", "url": "https://example.com/a(b)"}}, "nodes": []any{text("ok")}},
		text(" "),
		map[string]any{"object": "inline", "type": "link", "data": map[string]any{"ref": map[string]any{"kind": "anchor", "page": "p2", "anchor": "install"}}, "nodes": []any{text("anchor")}},
		text(" "),
		map[string]any{"object": "inline", "type": "mention", "data": map[string]any{"ref": map[string]any{"kind": "page", "page": "p9", "space": "sp9"}}},
		text(" "),
		map[string]any{"object": "inline", "type": "mention", "data": map[string]any{"ref": map[string]any{"kind": "user", "user": "u1"}}},
		map[string]any{"object": "inline", "type": "link", "data": map[string]any{"ref": map[string]any{"kind": "page", "page": "p2"}}, "nodes": []any{text("again")}},
	)))
	assert.Equal(t, "**bold** `code` ~~gone~~ 🚀 bad [ok](https://example.com/a%28b%29) [anchor](https://app.gitbook.com/s/sp1/setup#install) Elsewhere [again](https://app.gitbook.com/s/sp1/setup)\n", got)
	assert.Equal(t, []pageLink{{Page: "p2"}, {Space: "sp9", Page: "p9"}}, links, "each linked page once, in order; a person is not a link")
}

func TestMarkdownOfNothing(t *testing.T) {
	got, links := markdown(nil, nil)
	assert.Empty(t, got)
	assert.Empty(t, links)
}
