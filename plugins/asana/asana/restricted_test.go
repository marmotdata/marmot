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
			var named []string
			for _, a := range result.Assets {
				if a.AttachOnly {
					assert.Nil(t, a.Name)
					named = append(named, *a.MRN)
				}
			}
			assert.ElementsMatch(t, []string{"mrn://asset/goal/asana/7202", "mrn://asset/portfolio/asana/5102", "mrn://asset/custom-field/asana/6001"}, named)
			assert.Empty(t, f.reqs("GET", "/portfolios/5102"), "its items are not even read")
		})
	}
}
