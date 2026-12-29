package ownership

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOwnerSettingsLeaveOutClosedAccountsInEveryShape(t *testing.T) {
	closed := Accounts{names: map[string][]string{"gwen@x.io": {"gwen gone"}, "gil": {"gil gone"}}}
	for given, want := range map[string]string{
		`{"owner": "gwen@x.io"}`:                                                  `{}`,
		`{"ownedBy": "GWEN@x.io "}`:                                               `{}`,
		`{"owner_email": "gwen@x.io", "owner": "Gwen Gone", "tier": 1}`:           `{"tier": 1}`,
		`{"owner_email": "gwen@x.io", "owner": "Data team"}`:                      `{"owner": "Data team"}`,
		`{"owner": "gil", "owner_name": "Gil Gone"}`:                              `{}`,
		`{"owners": ["a", "b", "c", "d", "e", "gwen@x.io"]}`:                      `{"owners": ["a", "b", "c", "d", "e"]}`,
		`{"owners": "Gwen Gone <gwen@x.io>"}`:                                     `{}`,
		`{"owners": "Gone, Gwen <gwen@x.io>"}`:                                    `{}`,
		`{"owners": "lea@x.io, Gwen <gwen@x.io>"}`:                                `{"owners": "lea@x.io"}`,
		`{"owners": "airflow, gil"}`:                                              `{"owners": "airflow"}`,
		`{"owners": [{"name": "Gwen", "email": "gwen@x.io"}, {"name": "Lea"}]}`:   `{"owners": [{"name": "Lea"}]}`,
		`{"owners": {"technical": ["gil"], "business": ["lea"]}}`:                 `{"owners": {"business": ["lea"]}}`,
		`{"owners": ["gil"], "owners_from": "dbt"}`:                               `{}`,
		`{"owner": "acme", "owners": ["gil"], "owners_from": "CODEOWNERS"}`:       `{"owner": "acme"}`,
		`{"owners": ["gil", "lea"], "owners_from": "dbt"}`:                        `{"owners": ["lea"], "owners_from": "dbt"}`,
		`{"comment": "ask gwen@x.io", "steward": "gil", "owner": "gilbert"}`:      `{"comment": "ask gwen@x.io", "steward": "gil", "owner": "gilbert"}`,
		`{"owner": "Gwen Gone", "owners": [], "owners_from": "dbt", "owned": {}}`: `{"owner": "Gwen Gone", "owners": [], "owners_from": "dbt", "owned": {}}`,
	} {
		var metadata map[string]any
		require.NoError(t, json.Unmarshal([]byte(given), &metadata))
		got, err := json.Marshal(closed.Without(metadata))
		require.NoError(t, err)
		assert.JSONEq(t, want, string(got), given)
		before, err := json.Marshal(metadata)
		require.NoError(t, err)
		assert.JSONEq(t, given, string(before), "what is stored is not changed")
	}
	assert.Equal(t, map[string]any{"owners": []any{"lea"}}, closed.Without(map[string]any{"owners": []string{"gil", "lea"}}), "a plugin's own types")
	assert.Equal(t, map[string]any{"tier": 1}, Accounts{unread: true}.Without(map[string]any{"owners": []any{"lea"}, "owner": "x", "tier": 1}), "nobody is told unchecked")
}
