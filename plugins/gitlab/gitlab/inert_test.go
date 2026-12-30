package gitlab

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestInertText(t *testing.T) {
	for in, want := range map[string]string{
		"/merge":                       "/\u2060merge",
		"text\n  /tag v1":              "text\n  /\u2060tag v1",
		"see https://x/y":              "see https://x/y",
		"</details>\na/b":              "</details>\na/b",
		"Fix it [skip ci]":             "Fix it [\u2060skip ci]",
		"Closes #5":                    "Closes \u2060#5",
		"fixes: issue a/b#12":          "fixes: \u2060issue a/b#12",
		"Resolve https://x/-/issues/3": "Resolve \u2060https://x/-/issues/3",
		"Implements OPS-12":            "Implements \u2060OPS-12",
		"Fix the build, see #5":        "Fix the build, see #5",
		"[CI-Skip] and @me":            "[\u2060CI-Skip] and @\u2060me",
	} {
		assert.Equal(t, want, inert(in))
	}
}

func TestPostedTextRunsNoQuickAction(t *testing.T) {
	s := newStub(t)
	s.raw("GET /api/v4/projects/7/merge_requests/8", 200, `{"iid": 8, "state": "opened", "updated_at": "2026-12-01T10:00:00.000Z"}`)
	s.raw("POST /api/v4/projects/7/merge_requests/8/notes", 201, `{"id": 9}`)
	planAndExecute(t, s, s.engine(t, allowAll), request(toolCommentMR, map[string]any{"project": "acme/data/pipelines", "iid": int64(8), "body": "Fine\n/merge"}))
	assert.Contains(t, s.body("POST /api/v4/projects/7/merge_requests/8/notes"), "Fine\\n/\u2060merge")
}
