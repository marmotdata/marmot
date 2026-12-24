package actions

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A plugin notes who asked in a field of its own, and gives a list as it is on the target. So a name in a list is the state itself, and a change that sets it is another one.
func TestReviewWhoAskedIsLeftOutOfNoList(t *testing.T) {
	const without = `{"containers":[{"name":"app","env":[{"name":"OWNER"}]}]}`
	const with = `{"containers":[{"name":"app","env":[{"name":"OWNER","value":"ACTOR"}]}]}`
	for name, tc := range map[string]struct{ first, second, want string }{
		"control: not there": {without, without, StatusSucceeded},
		"control: the same":  {with, with, StatusSucceeded},
		"set":                {without, with, StatusPending},
		"taken away":         {with, without, StatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			after := tc.first
			before := `{"containers":[{"name":"app","image":"app:v2"}]}`
			h.undoTo(&before, &after)
			h.exactly(readBefore(h.request("bob", "rollout_undo")))
			h.clock = h.clock.Add(24 * time.Hour)
			after = tc.second
			assert.Equal(t, tc.want, h.propose(readBefore(h.request("bob", "rollout_undo"))).Status, "%s, then %s", tc.first, tc.second)
		})
	}
}
