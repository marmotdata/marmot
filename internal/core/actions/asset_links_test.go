package actions

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
)

// A link that Marmot made of two identifiers says nothing of who manages a thing or what depends on it, so a change is planned, held back and shown just as without it.
func TestALinkOfTwoIdentifiersChangesNothingAboutAChange(t *testing.T) {
	outcome := func(linked bool) (string, []Evidence, []string) {
		h := newHarness(t)
		h.unapproved()
		api := h.catalog("Deployment", "payments/api", nil, true)
		other := h.catalog("Application", "argocd/payments", map[string]any{"repo_url": "https://github.com/acme/deploy.git"}, false)
		if linked {
			host, ok := pluginsdk.HostIdentifier("api.example.com:443")
			require.True(t, ok)
			links := assetlinks.New(h.db, nil)
			ids := map[string]string{}
			for _, mrn := range []string{api, other} {
				var id string
				require.NoError(t, h.db.QueryRow(t.Context(), `SELECT id FROM assets WHERE mrn = $1`, mrn).Scan(&id))
				h.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ($1, 'run:x/x', 'native')`, id)
				ids[mrn] = id
			}
			_, err := links.Record(t.Context(), assetlinks.Run{Writer: "run:x/x", Standing: assetlinks.RanHere, Here: true, Assets: []assetlinks.Said{
				{AssetID: ids[api], AnswersTo: []pluginsdk.Identifier{host}, PointsAt: nil},
				{AssetID: ids[other], PointsAt: []pluginsdk.Pointer{host.As(pluginsdk.RelationRuns, pluginsdk.EvidenceInventory)}},
			}})
			require.NoError(t, err)
			require.NoError(t, links.Join(t.Context()))
			var n int
			require.NoError(t, h.db.QueryRow(t.Context(), `SELECT count(*) FROM asset_links`).Scan(&n))
			require.Equal(t, 1, n)
		}
		p := h.propose(h.overMCP("label"))
		return p.Status, p.PathEvidence, h.card(p).Lines(p)
	}
	status, evidence, card := outcome(false)
	withStatus, withEvidence, withCard := outcome(true)
	assert.Equal(t, status, withStatus)
	assert.Equal(t, StatusSucceeded, withStatus)
	assert.Equal(t, evidence, withEvidence)
	assert.Equal(t, card, withCard)
}
