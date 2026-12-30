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
	eng := "mrn://asset/team/linear/eng"
	open := []pluginsdk.Asset{{MRN: &eng, Type: teamType}}
	result := &pluginsdk.DiscoveryResult{Assets: open}
	letGo(pluginsdk.AcceptNotRead(t.Context()), result, left)
	assert.Equal(t, open, result.Assets, "nothing is unread")
	result.NotRead = []pluginsdk.NotRead{notListed("mrn://asset/team/linear/eng", issueType, "issues of some teams")}
	letGo(t.Context(), result, left)
	assert.Equal(t, open, result.Assets, "Marmot does not know unread parts")
	letGo(pluginsdk.AcceptNotRead(t.Context()), result, left)
	require.Len(t, result.Assets, 2)
	assert.True(t, result.Assets[1].AttachOnly)
	assert.Equal(t, "mrn://asset/team/linear/ops", *result.Assets[1].MRN)
}

// An issue of the private team can be in a project another team shares, where Marmot can't tell it from one that is unread.
func TestThePrivateTeamsIssuesAreNamedOnlyWhileSomethingIsUnread(t *testing.T) {
	for name, tc := range map[string]struct {
		refused string
		named   []string
		unread  int
	}{
		"everything is read":            {},
		"another team's are unread":     {"t-eng", []string{"mrn://asset/issue/linear/ops.ops-1", "mrn://asset/team/linear/ops"}, 1},
		"the private team's are unread": {"t-", []string{"mrn://asset/team/linear/ops"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.opsVisibility = "private"
			if tc.refused != "" {
				f.refuseIssues(tc.refused)
			}
			result, err := (&Source{endpoint: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testAPIKey})
			require.NoError(t, err)
			var named []string
			for _, a := range result.Assets {
				if a.AttachOnly {
					assert.Nil(t, a.Name)
					assert.Empty(t, a.Metadata)
					named = append(named, *a.MRN)
				}
			}
			assert.ElementsMatch(t, tc.named, named)
			assert.Len(t, result.NotRead, tc.unread)
			if tc.unread == 2 {
				assert.Equal(t, notListed("", issueType, "issues of some teams"), result.NotRead[1], "those in shared projects stay until they can be listed")
			}
		})
	}
}
