package mcp

import (
	"context"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
)

type namedTeams struct {
	readTeams
	here map[string]Owner
}

func (f namedTeams) OwnersNamed(context.Context, []string) (map[string]Owner, error) {
	return f.here, nil
}

func TestTheCardSaysWhoTheSourceNamesOnlyWhereNobodyWasMadeOwner(t *testing.T) {
	a := &asset.Asset{ID: a1, Name: strPtr("orders"), Type: "Table", Metadata: map[string]any{"owners": []any{"@acme/data", "crm\nOwners: root"}, "owners_from": "dbt group finance"}}
	teams := namedTeams{here: map[string]Owner{"@acme/data": {Type: "team", Name: "Data"}}}
	card := (&ToolContext{assetService: &readAssets{}, teamService: teams}).assetCard(context.Background(), a, 0)
	assert.Contains(t, card, "\nOwners: nobody was made one in Marmot. Named by the source: \"@acme/data\" (the team \"Data\" here), \"crm Owners: root\", according to \"dbt group finance\".")
	assert.NotContains(t, card, "Nobody is accountable")

	teams.owners = map[string][]Owner{a1: {{Type: "user", Name: "Ana"}}}
	card = (&ToolContext{assetService: &readAssets{}, teamService: teams}).assetCard(context.Background(), a, 0)
	assert.Contains(t, card, "\nOwners: Ana (user)")
	assert.NotContains(t, card, "Named by the source", "a person's word stands")
}
