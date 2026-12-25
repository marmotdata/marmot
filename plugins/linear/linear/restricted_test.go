package linear

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPrivateTeamIsReadOnlyWhenNamed(t *testing.T) {
	for name, visibility := range map[string]any{"private": "private", "inside a private team": "restricted", "not sent": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.opsVisibility = visibility
			result := f.discover(t, nil)
			assert.ElementsMatch(t, []string{"Engineering", "Platform", "ENG-1", "ENG-2"}, names(byName(result)))
			assert.Empty(t, result.NotRead, "what is left out isn't unread, or Marmot would keep it")
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "OPS")
			for _, q := range f.queries {
				assert.NotEqual(t, "t-ops", q["vars"].(map[string]any)["team"], "its issues are not even read")
			}

			assert.ElementsMatch(t, []string{"Operations", "Ops only", "OPS-1"}, names(byName(f.discover(t, map[string]any{"teams": []string{"ops"}}))))
		})
	}
}

// With a team's issues unread Marmot keeps what it does not find, unless it was in something the run read, so the private team is named.
func TestAPrivateTeamIsNamedWhenAnotherTeamsIssuesAreUnread(t *testing.T) {
	left := []leftOut{{"mrn://asset/team/linear/ops", teamType, provider}}
	result := &pluginsdk.DiscoveryResult{}
	letGo(pluginsdk.AcceptNotRead(t.Context()), result, left)
	assert.Empty(t, result.Assets, "nothing is unread")
	result.NotRead = []pluginsdk.NotRead{notListed("mrn://asset/team/linear/eng", issueType, "issues of some teams")}
	letGo(t.Context(), result, left)
	assert.Empty(t, result.Assets, "Marmot does not know unread parts")
	letGo(pluginsdk.AcceptNotRead(t.Context()), result, left)
	require.Len(t, result.Assets, 1)
	assert.True(t, result.Assets[0].AttachOnly)
	assert.Equal(t, "mrn://asset/team/linear/ops", *result.Assets[0].MRN)
}
