package asana

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TestOnlyWhatTheWorkspaceMaySeeIsKept makes one goal, portfolio and custom field private in turn, each called by the name its text must not show.
func TestOnlyWhatTheWorkspaceMaySeeIsKept(t *testing.T) {
	for name, setting := range map[string]any{"members only": "members_only", "private": "private", "not sent": nil, "not known here": "secret"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.goals[1]["privacy_setting"] = setting
			f.portfolios["1001"][1]["privacy_setting"] = setting
			f.customFields["1001"][0]["privacy_setting"] = setting
			f.projects["3001"]["custom_field_settings"].([]any)[0].(map[string]any)["custom_field"].(map[string]any)["privacy_setting"] = setting
			// Its only item was the private portfolio.
			f.items["5101"] = []map[string]any{ref("5102", "portfolio", "Infrastructure")}

			result, err := (&Source{baseURL: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testToken})
			require.NoError(t, err)
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			for _, gone := range []string{"Migrate the warehouse", "Infrastructure", "Priority", "How urgent"} {
				assert.NotContains(t, string(raw), gone)
			}
			for _, kept := range []string{"Reliable data", "Data roadmap", "Estimate", "Warehouse migration"} {
				assert.Contains(t, string(raw), kept)
			}
			assert.NotContains(t, string(raw), `"7202"`)
			assert.Empty(t, result.NotRead, "what is left out isn't unread, or Marmot would keep it")
			assert.Empty(t, f.reqs("GET", "/portfolios/5102"), "its items are not even read")
		})
	}
}

func TestAPrivateProjectIsLeftOutWithItsTasks(t *testing.T) {
	for name, tc := range map[string]struct {
		privacy, visibility any
		teams               []string
		member              string
		kept                bool
	}{
		"for the workspace":                    {"public_to_workspace", "public", nil, "", true},
		"for the workspace, team by request":   {"public_to_workspace", "request_to_join", nil, "", true},
		"for an open team":                     {"private_to_team", "public", nil, "", true},
		"for a team by request":                {"private_to_team", "request_to_join", nil, "", false},
		"for a team by request that is named":  {"private_to_team", "request_to_join", []string{"2001"}, "", true},
		"private":                              {"private", "public", nil, "", false},
		"private in a named team":              {"private", "public", []string{"2001"}, "", false},
		"private, team a member":               {"private", "public", nil, "2001", true},
		"private, other team a member":         {"private", "public", nil, "2002", false},
		"private, team by request a member":    {"private", "request_to_join", nil, "2001", false},
		"private, named team a member":         {"private", "secret", []string{"2001"}, "2001", true},
		"not sent":                             {nil, "public", nil, "", false},
		"not known here":                       {"other", "public", nil, "", false},
		"secret team":                          {"public_to_workspace", "secret", nil, "", false},
		"secret team that is named":            {"private_to_team", "secret", []string{"data platform"}, "", true},
		"team without a visibility":            {"public_to_workspace", nil, nil, "", false},
		"team of a visibility not known here ": {"public_to_workspace", "other", nil, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.projects["3001"]["privacy_setting"] = tc.privacy
			f.members = map[string][]string{"3001": {tc.member}}
			f.teams["1001"][0]["visibility"] = tc.visibility
			f.goals[0]["team"] = ref("2002", "team", "Marketing")
			result, err := (&Source{baseURL: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testToken, "teams": tc.teams})
			require.NoError(t, err)
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			for _, s := range []string{"Warehouse migration", "Move the orders table", "To do", "Copy orders"} {
				if tc.kept {
					assert.Contains(t, string(raw), s)
				} else {
					assert.NotContains(t, string(raw), s)
				}
			}
			if !tc.kept {
				assert.Empty(t, f.reqs("GET", "/projects/3001"), "its tasks are not even read")
			}
			if tc.teams == nil {
				assert.Contains(t, string(raw), "Write launch copy")
				if v := tc.visibility; v != "public" && v != "request_to_join" {
					assert.NotContains(t, string(raw), "Data Platform")
					assert.NotContains(t, string(raw), "Migrate the warehouse", "a secret team's goal goes with it")
				}
			}
			assert.Empty(t, result.NotRead)
		})
	}
}

func TestAPrivateProjectWhoseMembersCannotBeRead(t *testing.T) {
	for status, fails := range map[int]bool{404: false, 403: true, 400: true} {
		f := newFake(t)
		f.projects["3001"]["privacy_setting"] = "private"
		f.fail["/memberships"] = status
		result, err := (&Source{baseURL: f.srv.URL}).Discover(t.Context(), pluginsdk.RawConfig{"token": testToken})
		if fails {
			require.Error(t, err, status)
			continue
		}
		require.NoError(t, err, status)
		for _, a := range result.Assets {
			assert.NotEqual(t, "Warehouse migration", *a.Name)
		}
	}
}

// The team list holds the teams the account may see, so it does not say who may see a goal's team that is not in it.
func TestAGoalOfATeamThatIsNotListedIsLeftOut(t *testing.T) {
	f := newFake(t)
	f.goals[1]["team"] = ref("2999", "team", "Unlisted")
	raw, err := json.Marshal(discover(t, f, pluginsdk.RawConfig{}))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "Migrate the warehouse")
	assert.Contains(t, string(raw), "Reliable data")
}
