package runs

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A pipeline that stops sending a glossary term withdraws itself from it, and the term goes when nobody describes it, as assets do.

type glossaryFixture struct {
	communityFixture
	pool *pgxpool.Pool
}

// failingSync is the glossary service with a sync that fails, as a database error would make it.
type failingSync struct{ glossary.Service }

func (failingSync) SyncTerms(context.Context, string, []glossary.TermInput) (*glossary.SyncResult, error) {
	return nil, errors.New("connection reset")
}

func newGlossaryFixture(t *testing.T) glossaryFixture {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	terms := glossary.NewPostgresRepository(pool, recorder)
	glossaryService := glossary.NewService(terms)
	svc := NewService(NewPostgresRepository(pool), assets, lineageService, glossaryService, nil, recorder)
	return glossaryFixture{
		communityFixture: communityFixture{svc: svc, assets: assets, glossary: glossaryService, terms: terms, lineage: lineageService},
		pool:             pool,
	}
}

func terms(names ...string) []GlossaryTermInput {
	out := make([]GlossaryTermInput, len(names))
	for i, n := range names {
		out[i] = GlossaryTermInput{Name: n, Definition: n + " defined"}
	}
	return out
}

func (f glossaryFixture) live(t *testing.T, name string) bool {
	t.Helper()
	_, err := f.terms.GetByName(context.Background(), name)
	if errors.Is(err, glossary.ErrNotFound) {
		return false
	}
	require.NoError(t, err)
	return true
}

func (f glossaryFixture) person(t *testing.T) []glossary.OwnerInput {
	t.Helper()
	var userID string
	require.NoError(t, f.pool.QueryRow(context.Background(), `INSERT INTO users (username, name) VALUES ('sam', 'Sam') RETURNING id::text`).Scan(&userID))
	return []glossary.OwnerInput{{ID: userID, Type: "user"}}
}

func TestARunRemovesTheTermsItNoLongerSends(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue", "Churn")})

	r := f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue")})
	require.NotNil(t, r.Glossary)
	assert.Equal(t, 1, r.Glossary.TermsRemoved)
	assert.True(t, f.live(t, "Revenue"))
	assert.False(t, f.live(t, "Churn"))

	// Sending it again brings it back as a new term.
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue", "Churn")})
	assert.True(t, f.live(t, "Churn"))
}

func TestARunNeverRemovesATermAPersonCreated(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	owners := f.person(t)
	_, err := f.glossary.Create(ctx, glossary.CreateTermInput{Name: "Revenue", Definition: "Money in.", Owners: owners})
	require.NoError(t, err)
	// A term a person made before writers were recorded has no manual writer, only its owners.
	_, err = f.glossary.Create(ctx, glossary.CreateTermInput{Name: "Margin", Definition: "What is left.", Owners: owners})
	require.NoError(t, err)
	_, err = f.pool.Exec(ctx, `DELETE FROM glossary_term_writers t USING glossary_terms g WHERE g.id = t.term_id AND g.name = 'Margin'`)
	require.NoError(t, err)

	// The pipeline adopts both terms by name, then stops sending them.
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue", "Margin")})
	r := f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Churn")})

	assert.True(t, f.live(t, "Revenue"))
	assert.True(t, f.live(t, "Margin"))
	require.NotNil(t, r.Glossary)
	assert.Zero(t, r.Glossary.TermsRemoved)
}

func TestARunNeverRemovesATermAnotherPipelineSends(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	f.mustRun(t, "finance", "glossaryfile", batch{terms: terms("Revenue")})
	f.mustRun(t, "sales", "datahub", batch{terms: terms("Revenue")})

	f.mustRun(t, "finance", "glossaryfile", batch{terms: terms("Churn")})
	assert.True(t, f.live(t, "Revenue"), "removed while another pipeline still sends it")

	f.mustRun(t, "sales", "datahub", batch{terms: terms("Churn")})
	assert.False(t, f.live(t, "Revenue"), "kept after the last pipeline that sent it stopped")
}

// An asset a person has edited keeps a manual contribution and outlives the pipelines that found it; a term a person has edited does the same.
func TestARunKeepsAnImportedTermAPersonEdited(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue", "Churn")})
	revenue, err := f.terms.GetByName(ctx, "Revenue")
	require.NoError(t, err)
	edited := "Money in, before refunds."
	_, err = f.glossary.Update(ctx, revenue.ID, glossary.UpdateTermInput{Definition: &edited})
	require.NoError(t, err)

	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Other")})
	assert.True(t, f.live(t, "Revenue"), "a term a person edited was removed")
	assert.False(t, f.live(t, "Churn"))
}

// A failed run never sends its batch. One whose glossary write fails part way removes nothing either, since it cannot tell which terms it still sends.
func TestARunWhoseGlossaryWriteFailsRemovesNothing(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue", "Churn")})

	failing := f.svc.(*service)
	failing.glossaryService = failingSync{f.glossary}
	r := f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue")})
	assert.Nil(t, r.Glossary)
	assert.True(t, f.live(t, "Churn"))
}

// A run that succeeds and sends no assets withdraws the pipeline from every asset it found before; one that sends no terms does the same to terms.
func TestASuccessfulRunWithNoTermsRemovesThePipelinesTerms(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	customers := []CreateAssetInput{pgTable("customers")}
	f.mustRun(t, "glossary", "glossaryfile", batch{assets: customers, terms: terms("Revenue")})
	// A pipeline that never sent terms has nothing to withdraw.
	f.mustRun(t, "warehouse", "postgresql", batch{assets: []CreateAssetInput{pgTable("orders")}})

	r := f.mustRun(t, "glossary", "glossaryfile", batch{})
	assert.True(t, f.live(t, "Revenue"), "a run that found nothing at all says nothing about the terms")
	assert.Len(t, r.Warnings, 1)

	r = f.mustRun(t, "glossary", "glossaryfile", batch{assets: customers})
	require.NotNil(t, r.Glossary)
	assert.Equal(t, 1, r.Glossary.TermsRemoved)
	assert.False(t, f.live(t, "Revenue"))
}

// Removing a term does what deleting it in Marmot does: the term alone is deleted and a child stays, still pointing at it.
func TestRemovingAParentTermLeavesItsChildren(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: []GlossaryTermInput{
		{Name: "Metrics", Definition: "Numbers."},
		{Name: "Churn", Definition: "Customers lost.", Parent: "Metrics"},
	}})
	metrics, err := f.terms.GetByName(ctx, "Metrics")
	require.NoError(t, err)

	f.mustRun(t, "glossary", "glossaryfile", batch{terms: []GlossaryTermInput{{Name: "Churn", Definition: "Customers lost.", Parent: "Metrics"}}})
	assert.False(t, f.live(t, "Metrics"))
	churn, err := f.terms.GetByName(ctx, "Churn")
	require.NoError(t, err)
	require.NotNil(t, churn.ParentTermID)
	assert.Equal(t, metrics.ID, *churn.ParentTermID)
}

func TestDestroyingAPipelineRemovesItsTerms(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	f.mustRun(t, "glossary", "glossaryfile", batch{terms: terms("Revenue", "Shared")})
	f.mustRun(t, "other", "datahub", batch{terms: terms("Shared")})

	r, err := f.svc.DestroyPipeline(context.Background(), "glossary")
	require.NoError(t, err)
	assert.Equal(t, 1, r.GlossaryTermsDeleted)
	assert.False(t, f.live(t, "Revenue"))
	assert.True(t, f.live(t, "Shared"))
}

// An owner's first run takes over the earlier baseline without removing anything, as it does for assets, and the next run removes as usual.
func TestAnOwnersFirstRunRemovesNoTerms(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	legacy, err := f.svc.StartRunAs(ctx, "glossary", "glossaryfile", "tester", "", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = f.svc.ProcessEntities(ctx, legacy.RunID, []CreateAssetInput{pgTable("orders")}, nil, nil, nil, terms("Revenue", "Churn"), "glossary", "glossaryfile")
	require.NoError(t, err)
	require.NoError(t, f.svc.CompleteRun(ctx, legacy.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))

	f.mustRun(t, "glossary", "glossaryfile", batch{assets: []CreateAssetInput{pgTable("orders")}, terms: terms("Revenue")})
	assert.True(t, f.live(t, "Churn"), "an inherited baseline removed a term")

	f.mustRun(t, "glossary", "glossaryfile", batch{assets: []CreateAssetInput{pgTable("orders")}, terms: terms("Other")})
	assert.False(t, f.live(t, "Revenue"), "the owner's own term was kept after it stopped sending it")
}

func TestATermLinksToRelatedTermsAndExistingAssets(t *testing.T) {
	t.Parallel()
	f := newGlossaryFixture(t)
	ctx := context.Background()
	f.mustRun(t, "warehouse", "postgresql", batch{assets: []CreateAssetInput{pgTable("customers")}})
	orders := pgTable("orders")
	missing := pgTable("nowhere")

	r := f.mustRun(t, "glossary", "glossaryfile", batch{
		assets: []CreateAssetInput{orders},
		terms: []GlossaryTermInput{
			{Name: "Revenue", Definition: "Money in.", RelatedTerms: []string{"Profit", "Unknown", "Revenue"}, AssetMRNs: []string{*orders.MRN, *pgTable("customers").MRN, *missing.MRN}},
			{Name: "Profit", Definition: "Money kept."},
		},
	})
	require.NotNil(t, r.Glossary)
	assert.Equal(t, 2, r.Glossary.AssetsLinked)

	revenue, err := f.terms.GetByName(ctx, "Revenue")
	require.NoError(t, err)
	profit, err := f.terms.GetByName(ctx, "Profit")
	require.NoError(t, err)
	related, err := f.glossary.GetRelatedTerms(ctx, profit.ID)
	require.NoError(t, err)
	require.Len(t, related, 1, "related terms are linked both ways, and unknown names and the term itself are skipped")
	assert.Equal(t, revenue.ID, related[0].ID)

	for _, m := range []string{*orders.MRN, *pgTable("customers").MRN} {
		linked, err := f.assets.GetTerms(ctx, f.get(t, m).ID)
		require.NoError(t, err)
		require.Len(t, linked, 1, m)
		assert.Equal(t, "Revenue", linked[0].TermName)
	}
	assert.Nil(t, f.get(t, *missing.MRN), "a term created an asset")

	// The same run again writes nothing new.
	r = f.mustRun(t, "glossary", "glossaryfile", batch{assets: []CreateAssetInput{orders}, terms: []GlossaryTermInput{
		{Name: "Revenue", Definition: "Money in.", RelatedTerms: []string{"Profit"}, AssetMRNs: []string{*orders.MRN}},
		{Name: "Profit", Definition: "Money kept."},
	}})
	assert.Zero(t, r.Glossary.TermsUpdated)
	assert.Zero(t, r.Glossary.TermsCreated)
}

// A community plugin links only its own terms and the assets its own pipelines describe.
func TestACommunityPluginLinksOnlyWhatItOwns(t *testing.T) {
	t.Parallel()
	f := newCommunityFixture(t, approvals{"alice/foo": allCapabilities})
	ctx := context.Background()
	_, err := f.glossary.SyncTerms(ctx, "postgresql", []glossary.TermInput{{Name: "Customer", Definition: "A paying customer"}})
	require.NoError(t, err)
	foreign := pgTable("customers")
	f.mustRun(t, "warehouse", "postgresql", batch{assets: []CreateAssetInput{foreign}})
	mine := pgTable("accounts")

	f.mustRun(t, "p", "alice/foo", batch{assets: []CreateAssetInput{mine}, terms: []GlossaryTermInput{
		{Name: "Account", Definition: "An account", RelatedTerms: []string{"Customer"}, AssetMRNs: []string{*mine.MRN, *foreign.MRN}},
	}})

	customer, err := f.terms.GetByName(ctx, "Customer")
	require.NoError(t, err)
	related, err := f.glossary.GetRelatedTerms(ctx, customer.ID)
	require.NoError(t, err)
	assert.Empty(t, related, "a community term was related to a term it does not own")
	linked, err := f.assets.GetTerms(ctx, f.get(t, *foreign.MRN).ID)
	require.NoError(t, err)
	assert.Empty(t, linked, "a community term was linked to an asset it does not describe")
	linked, err = f.assets.GetTerms(ctx, f.get(t, *mine.MRN).ID)
	require.NoError(t, err)
	assert.Len(t, linked, 1)
}
