package gitlab

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestInertText(t *testing.T) {
	for in, want := range map[string]string{
		"/merge":            "/\u2060merge",
		"text\n  /tag v1":   "text\n  /\u2060tag v1",
		"see https://x/y":   "see https://x/y",
		"</details>\na/b":   "</details>\na/b",
		"Fix it [skip ci]":  "Fix it [\u2060skip ci]",
		"[CI-Skip] and @me": "[\u2060CI-Skip] and @\u2060me",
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
