package team

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestATeamSummaryIsSentWithItsCounts(t *testing.T) {
	raw, err := json.Marshal(&TeamSummary{Team: Team{ID: "t1", Name: "Nursery"}, MemberCount: 3, AssetCount: 2, WebhookCount: 1, SSOGroups: []SSOGroupRef{}})
	require.NoError(t, err)
	for _, want := range []string{`"mrn":"mrn://team/nursery"`, `"id":"t1"`, `"member_count":3`, `"asset_count":2`, `"webhook_count":1`, `"sso_groups":[]`} {
		assert.Contains(t, string(raw), want)
	}
}
