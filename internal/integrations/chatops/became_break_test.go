package chatops

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

var everyStatus = []string{
	actions.StatusPending, actions.StatusApproving, actions.StatusExecuting, actions.StatusSucceeded, actions.StatusUndone, actions.StatusRejected,
	actions.StatusExpired, actions.StatusStale, actions.StatusRefused, actions.StatusFailed, "",
}

func TestNoNameInACardIsMarkup(t *testing.T) {
	const evil = "*Eve* <!channel> [x](https://evil.example)\n# big `c`"
	for _, status := range everyStatus {
		for _, cancelled := range []bool{false, true} {
			p := &actions.Proposal{Status: status, Cancelled: cancelled, DecidedByName: evil, DecidedBy: "user:eve"}
			p.Approvals = []actions.Approval{{Name: evil, Username: "eve"}, {Name: "Bob", Username: "bob"}}
			body := changeCard(p, nil, "Late orders", status, "", chat.Limits{}).Body
			assert.NotContains(t, body, "<!channel>", status)
			assert.NotContains(t, body, "](https", status)
			assert.NotContains(t, strings.ReplaceAll(body, `\*`, ""), "*", status)
			assert.NotContains(t, body, "\n#", status)
			assert.Equal(t, evil, p.Approvals[0].Name, "the change itself is left alone")
		}
	}
}

// A channel that may not see a change is told how it stands and nothing that is not known there to be so.
func TestACardOfAChangeAChannelMayNotSee(t *testing.T) {
	for _, status := range everyStatus {
		c := changeCard(nil, nil, "", status, "", chat.Limits{})
		t.Logf("%q: %s | %s", status, c.Title, c.Body)
		assert.NotEmpty(t, c.Title, status)
		assert.NotEmpty(t, c.Body, status)
	}
	assert.NotContains(t, changeCard(nil, nil, "", actions.StatusFailed, "", chat.Limits{}).Title, "by .")
}

func TestACancelledRefusedOrExpiredChangeInAChannel(t *testing.T) {
	card := func(p actions.Proposal) string {
		c := changeCard(&p, nil, "Late orders", p.Status, "", chat.Limits{})
		return c.Title + " | " + c.Body
	}
	assert.Equal(t, "A change by Late orders was cancelled | Cancelled by Ada. Nothing changed.", card(actions.Proposal{Status: actions.StatusRejected, Cancelled: true, DecidedByName: "Ada"}))
	assert.Equal(t, "A change by Late orders was declined | Declined by Ada. Nothing changed.", card(actions.Proposal{Status: actions.StatusRejected, DecidedByName: "Ada"}))
	assert.Equal(t, "A change by Late orders was declined | Declined. Nothing changed.", card(actions.Proposal{Status: actions.StatusRejected}))
	assert.Equal(t, "A change by Late orders expired | Nobody decided in time, so nothing changed.", card(actions.Proposal{Status: actions.StatusExpired}))
	assert.Equal(t, "A change by Late orders did not run as planned | Marmot did not run it. Its page says why.", card(actions.Proposal{Status: actions.StatusRefused}))
}
