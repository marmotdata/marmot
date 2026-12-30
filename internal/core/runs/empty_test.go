package runs

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

var (
	shop, crm      = labMRN("database", "shop"), labMRN("database", "crm")
	public, stock  = labMRN("schema", "public"), labMRN("schema", "stock")
	orders, items  = labMRN("table", "orders"), labMRN("table", "items")
	contacts       = labMRN("table", "contacts")
	everythingRead = []string{shop, crm, public, stock, orders, items, contacts}
)

// server is two databases: shop has the schemas public, with the table orders, and stock, with the table items, and crm has the table contacts and no schemas.
func server() harvest {
	return harvest{
		assets: []CreateAssetInput{lab("database", "shop"), lab("database", "crm"), lab("schema", "public"), lab("schema", "stock"), lab("table", "orders"), lab("table", "items"), lab("table", "contacts")},
		edges: []LineageInput{
			edge("CONTAINS", shop, public), edge("CONTAINS", shop, stock), edge("CONTAINS", public, orders), edge("CONTAINS", stock, items), edge("CONTAINS", crm, contacts),
			edge("FOREIGN_KEY", items, orders),
		},
	}
}

func only(names ...string) harvest {
	all, wanted := server(), map[string]bool{}
	var h harvest
	for _, n := range names {
		wanted[n] = true
	}
	for _, a := range all.assets {
		if wanted[*a.MRN] {
			h.assets = append(h.assets, a)
		}
	}
	for _, l := range all.edges {
		if wanted[l.Source] && wanted[l.Target] {
			h.edges = append(h.edges, l)
		}
	}
	return h
}

// run is one completed run of a plugin that doesn't say what it could not read.
func (e *notReadEnv) emptyRun(t *testing.T, h harvest) *ProcessAssetsResponse {
	t.Helper()
	ctx := context.Background()
	run, err := e.service.StartRunAs(ctx, e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := e.service.ProcessEntities(ctx, run.RunID, h.assets, h.edges, nil, nil, h.terms, e.pipeline, "proxmox")
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{Warnings: response.Warnings}, ""))
	return response
}

func (e *notReadEnv) present(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, m := range everythingRead {
		if e.has(t, m) {
			out = append(out, m)
		}
	}
	return out
}

func (e *notReadEnv) byMRN(t *testing.T, m string) *asset.Asset {
	t.Helper()
	a, err := e.assets.GetByMRN(context.Background(), m)
	require.NoError(t, err)
	return a
}

func TestAContainerFoundEmptyKeepsWhatItHeld(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sends harvest
		gone  []string
		kept  string
	}{
		"one database of two":             {only(shop, public, stock, orders, items, crm), nil, "1 asset"},
		"a database without its schemas":  {only(shop, crm, contacts), nil, "4 assets"},
		"a schema without its tables":     {only(shop, public, stock, items, crm, contacts), nil, "1 asset"},
		"both databases":                  {only(shop, crm), nil, "5 assets"},
		"nothing at all":                  {harvest{}, nil, "7 assets"},
		"a database that is gone":         {only(crm, contacts), []string{shop, public, stock, orders, items}, ""},
		"a schema that is gone":           {only(shop, public, orders, crm, contacts), []string{stock, items}, ""},
		"one schema gone and one emptied": {only(shop, public, crm, contacts), []string{stock, items}, "1 asset"},
		"everything where it was":         {server(), nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newNotReadEnv(t)
			e.emptyRun(t, server())
			ids := map[string]string{}
			for _, m := range everythingRead {
				ids[m] = e.byMRN(t, m).ID
			}
			note := "Ask Ana before changing this."
			_, err := e.assets.Update(context.Background(), ids[orders], asset.UpdateInput{UserDescription: &note})
			require.NoError(t, err)

			var want []string
			for _, m := range everythingRead {
				// A person wrote on orders, which holds it back no more than the others.
				if !contains(tc.gone, m) {
					want = append(want, m)
				}
			}
			for range 3 {
				response := e.emptyRun(t, tc.sends)
				assert.Equal(t, want, e.present(t))
				if tc.kept == "" {
					for _, w := range response.Warnings {
						assert.NotContains(t, w, "found nothing")
					}
					continue
				}
				require.Len(t, response.Warnings, 1)
				assert.Contains(t, response.Warnings[0], "Marmot kept the "+tc.kept+" it knew")
				assert.Contains(t, response.Warnings[0], "The login may be shut out")
			}

			response := e.emptyRun(t, server())
			assert.Empty(t, response.Warnings, "a good run says nothing")
			for _, m := range everythingRead {
				if !contains(tc.gone, m) {
					assert.Equal(t, ids[m], e.byMRN(t, m).ID, "%s is the same asset", m)
				}
			}
			assert.Equal(t, note, *e.byMRN(t, orders).UserDescription)

			e.emptyRun(t, only(shop, public, orders, crm, contacts))
			assert.False(t, e.has(t, items), "an asset that is gone from a source that was read goes")
		})
	}
}

func contains(list []string, m string) bool {
	for _, l := range list {
		if l == m {
			return true
		}
	}
	return false
}

func TestDeletingTheEmptiedContainerSaysNothingOfWhatItHeld(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	ctx := context.Background()
	e.emptyRun(t, server())
	e.emptyRun(t, only(shop, crm, contacts))
	require.True(t, e.has(t, orders))

	require.NoError(t, e.assets.Delete(ctx, e.byMRN(t, shop).ID))
	response := e.emptyRun(t, only(shop, crm, contacts))
	assert.Equal(t, everythingRead, e.present(t))
	assert.Len(t, response.Warnings, 1)

	// The same for a kept schema that the run doesn't send, and for a run that finds nothing.
	e.emptyRun(t, server())
	e.emptyRun(t, only(shop, crm, contacts))
	require.NoError(t, e.assets.Delete(ctx, e.byMRN(t, stock).ID))
	e.emptyRun(t, only(shop, crm, contacts))
	assert.Equal(t, []string{shop, crm, public, orders, items, contacts}, e.present(t))
	require.NoError(t, e.assets.Delete(ctx, e.byMRN(t, crm).ID))
	e.emptyRun(t, harvest{})
	assert.Equal(t, []string{shop, public, orders, items, contacts}, e.present(t))
}

func TestWhatTheFilterLeavesOutIsNotKept(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	ctx := context.Background()
	e.emptyRun(t, server())
	send := func(h harvest, filter map[string]any) *ProcessAssetsResponse {
		run, err := e.service.StartRunAs(ctx, e.pipeline, "proxmox", "tester", e.owner, plugin.RawPluginConfig{"filter": filter, "password": "hunter2"})
		require.NoError(t, err)
		assert.NotContains(t, run.Config, "password", "a setting that may be secret is not stored for a plugin Marmot doesn't have")
		response, err := e.service.ProcessEntities(ctx, run.RunID, h.assets, h.edges, nil, nil, nil, e.pipeline, "proxmox")
		require.NoError(t, err)
		require.NoError(t, e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
		return response
	}
	response := send(only(shop, public, stock, orders, items, crm), map[string]any{"exclude": []string{"contacts"}})
	assert.False(t, e.has(t, contacts))
	assert.Empty(t, response.Warnings)

	response = send(harvest{}, map[string]any{"include": []string{"^orders$"}})
	assert.Equal(t, []string{orders}, e.present(t), "only what the filter lets through may have gone unread")
	assert.Len(t, response.Warnings, 1)
}

func TestAnEmptiedContainerInOnePipelineLeavesTheOthersAlone(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.emptyRun(t, server())
	e.pipeline = "second"
	e.emptyRun(t, server())
	e.emptyRun(t, only(shop, crm))
	e.pipeline = "lab"
	e.emptyRun(t, only(shop, public, orders, crm, contacts))
	assert.True(t, e.has(t, items), "the second pipeline still keeps it")
	e.pipeline = "second"
	e.emptyRun(t, only(shop, public, orders, crm, contacts))
	assert.False(t, e.has(t, items), "nobody has it any more")
}

func TestWhatIsMissingFromASourceReadInFullIsGone(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.emptyRun(t, server())
	e.emptyRun(t, only(shop, crm))
	require.Equal(t, everythingRead, e.present(t))
	response := e.harvest(t, only(shop, crm, public, orders))
	assert.Equal(t, []string{shop, crm, public, orders}, e.present(t))
	assert.Empty(t, response.Warnings)
}

// sending is ReadInFull for a run that sends assets. One that sends none stands for a source that is taken away on purpose.
func sending(ctx context.Context, assets []CreateAssetInput) context.Context {
	if len(assets) == 0 {
		return RemoveAll(ctx)
	}
	return ReadInFull(ctx)
}

// A login that lost every right sees an empty source, where a real removal nearly always leaves a container.
func TestASourceReadInFullAndFoundEmptyKeepsEverything(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	e.harvest(t, server())
	for range 2 {
		response := e.harvest(t, harvest{})
		assert.Equal(t, everythingRead, e.present(t))
		require.Len(t, response.Warnings, 1)
		assert.Contains(t, response.Warnings[0], fmt.Sprintf("This run found no assets. Marmot kept the %d assets it knew", len(everythingRead)))
	}
	response := e.harvest(t, only(shop))
	assert.Equal(t, []string{shop, public, stock, orders, items}, e.present(t), "with one container left it is taken at its word again, but for the types of which nothing is left")
	assert.Len(t, response.Warnings, 1)
	response = e.harvest(t, only(shop, public, orders))
	assert.Equal(t, []string{shop, public, orders}, e.present(t))
	assert.Empty(t, response.Warnings)
}

// A write that fails says nothing about the source, which still has the asset.
func TestAnAssetThatCouldNotBeUpdatedStays(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	ctx := context.Background()
	e.harvest(t, server())
	id := e.byMRN(t, orders).ID
	_, err := e.pool.Exec(ctx, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	require.NoError(t, err)
	_, err = e.pool.Exec(ctx, `CREATE TRIGGER refuse BEFORE INSERT OR UPDATE ON asset_contributions FOR EACH ROW WHEN (NEW.asset_id = '`+id+`') EXECUTE FUNCTION refuse()`)
	require.NoError(t, err)

	changed := server()
	for i := range changed.assets {
		changed.assets[i].Metadata = map[string]any{"owner": "ana"}
	}
	response := e.harvest(t, changed)
	assert.Empty(t, response.StaleEntitiesRemoved)
	assert.Equal(t, id, e.byMRN(t, orders).ID)

	_, err = e.pool.Exec(ctx, `DROP TRIGGER refuse ON asset_contributions`)
	require.NoError(t, err)
	e.harvest(t, changed)
	assert.Equal(t, "ana", e.byMRN(t, orders).Metadata["owner"], "the next run tries again")
	e.harvest(t, only(shop, crm, public, stock, items, contacts))
	assert.False(t, e.has(t, orders))
}
