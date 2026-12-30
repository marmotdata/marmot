package atlassian

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func spacesCall(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/spaces" }

// Nearly every login has a personal space of its own, so one that lost the team's spaces still sees that one.
func TestTester_OnlyAPersonalSpaceIsLeft(t *testing.T) {
	f := newFake(t)
	f.answer(spacesCall, map[string]any{"results": []any{map[string]any{"id": "s9", "key": "~me", "name": "Me", "type": "personal", "status": "current"}}, "_links": map[string]any{}})
	result := f.discover(t, f.tokenConfig(nil))
	assert.NotEmpty(t, result.NotRead, "no space is sent and nothing says so")
}

// Turned off, a product isn't named.
func TestTester_AProductTurnedOffIsNotNamed(t *testing.T) {
	for _, off := range []string{"include_jira", "include_confluence"} {
		f := newFake(t)
		assert.Empty(t, f.discover(t, f.tokenConfig(map[string]any{off: false})).NotRead)
	}
}
