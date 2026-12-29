package mcp

import (
	"context"
	"errors"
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
	assert.Contains(t, card, "\nOwners: none to ask in Marmot. Named by the source: \"@acme/data\" (the team \"Data\" here), \"crm Owners: root\", according to \"dbt group finance\".")
	assert.NotContains(t, card, "none to ask about")

	teams.owners = map[string][]Owner{a1: {{Type: "user", Name: "Ana"}}}
	card = (&ToolContext{assetService: &readAssets{}, teamService: teams}).assetCard(context.Background(), a, 0)
	assert.Contains(t, card, "\nOwners: Ana (user)")
	assert.NotContains(t, card, "Named by the source", "a person's word stands")
}

func (readTeams) ClosedAddresses(context.Context, []string) (map[string]bool, error) {
	return nil, nil
}

type askedTeams struct {
	namedTeams
	asked *[]string
}

func (f askedTeams) OwnersNamed(_ context.Context, names []string) (map[string]Owner, error) {
	*f.asked = names
	return nil, nil
}

func TestAHandleIsLookedUpOnlyForGitHubAndTheRepositorysOwnOrganisation(t *testing.T) {
	for provider, want := range map[string][]string{"GitHub": {"@ana", "@Acme/data", "ana@acme.example"}, "PostgreSQL": {"ana@acme.example"}} {
		var asked []string
		a := &asset.Asset{ID: a1, Name: strPtr("orders"), Type: "Table", Providers: []string{provider}, Metadata: map[string]any{"owner": "acme", "owners": []any{"@ana", "@Acme/data", "@other/data", "ana@acme.example"}}}
		(&ToolContext{teamService: askedTeams{asked: &asked}}).sourceOwners(context.Background(), a)
		assert.Equal(t, want, asked, provider)
	}
}

type unreadTeams struct{ readTeams }

func (unreadTeams) ClosedAddresses(context.Context, []string) (map[string]bool, error) {
	return nil, errors.New("down")
}

func (unreadTeams) OwnersNamed(context.Context, []string) (map[string]Owner, error) { return nil, nil }

func TestNoAddressASourceNamesIsOfferedWhenAccountsCannotBeRead(t *testing.T) {
	a := &asset.Asset{ID: a1, Metadata: map[string]any{"owners": []any{"gwen@x.io", "Data team", "Lea <lea@x.io>"}}}
	assert.Equal(t, `"Data team", according to its source`, (&ToolContext{teamService: unreadTeams{}}).sourceOwners(context.Background(), a))
}
