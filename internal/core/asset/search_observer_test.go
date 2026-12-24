package asset

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type searchHeard []string

func (h *searchHeard) OnEntityChanged(_ context.Context, kind, id string) {
	*h = append(*h, "changed "+kind+" "+id)
}

func (h *searchHeard) OnEntityDeleted(_ context.Context, kind, id string) {
	*h = append(*h, "deleted "+kind+" "+id)
}

func (h *searchHeard) since() []string {
	heard := *h
	*h = nil
	return heard
}

func TestASearchIndexHearsOfQuietChangesToo(t *testing.T) {
	ctx := t.Context()
	svc := NewService(NewPostgresRepository(pgtest.TempDB(t), quietRecorder{}))
	heard := &searchHeard{}
	svc.SetSearchObserver(heard)
	stub := false
	create := func(name string) *Asset {
		mrn := "mrn://asset/table/postgresql/" + name
		a, err := svc.Create(ctx, CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"PostgreSQL"}, CreatedBy: "test"})
		require.NoError(t, err)
		return a
	}
	a, other := create("orders"), create("orders_copy")
	assert.Equal(t, []string{"changed asset " + a.ID, "changed asset " + other.ID}, heard.since())
	changed := []string{"changed asset " + a.ID}

	description := "All about osprey"
	fields := ContributionFields{Description: &description, Schema: map[string]string{"columns": `[{"name":"osprey_no"}]`}, Metadata: map[string]any{"rows": 1}}
	_, err := svc.Contribute(ctx, a.ID, "pipeline", RoleNative, fields, true)
	require.NoError(t, err)
	assert.Equal(t, changed, heard.since(), "what a pipeline finds")
	_, err = svc.Contribute(ctx, a.ID, "pipeline", RoleNative, fields, true)
	require.NoError(t, err)
	assert.Empty(t, heard.since(), "a run that finds nothing new")
	_, err = svc.Contribute(ctx, a.ID, "pipeline", RoleNative, ContributionFields{Description: &description, Schema: map[string]string{"columns": `[{"name":"heron_no"}]`}, Metadata: fields.Metadata}, true)
	require.NoError(t, err)
	assert.Equal(t, changed, heard.since(), "new columns alone")
	_, err = svc.Update(ctx, a.ID, UpdateInput{Sources: []AssetSource{{Name: "postgresql"}}, SkipNotification: true})
	require.NoError(t, err)
	assert.Empty(t, heard.since(), "when a source last looked is not searched")
	mention, mentioned := "mention", "mrn://asset/table/postgresql/mention"
	m, err := svc.Create(ctx, CreateInput{Name: &mention, MRN: &mentioned, Type: "table", Providers: []string{"PostgreSQL"}, CreatedBy: "test", IsStub: true})
	require.NoError(t, err)
	assert.Empty(t, heard.since(), "a mention alone is not searched")
	_, err = svc.Update(ctx, m.ID, UpdateInput{IsStub: &stub, SkipNotification: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"changed asset " + m.ID}, heard.since(), "a mention that becomes an asset")
	_, err = svc.AddTag(ctx, a.ID, "falconry")
	require.NoError(t, err)
	assert.Equal(t, changed, heard.since(), "a tag")
	_, err = svc.Update(ctx, a.ID, UpdateInput{UserDescription: &description, SkipNotification: true})
	require.NoError(t, err)
	assert.Equal(t, changed, heard.since(), "a description given with a new asset")
	require.NoError(t, svc.MoveMRN(ctx, a.ID, "mrn://asset/table/postgresql/shop.orders", "test"))
	assert.Equal(t, changed, heard.since(), "a new MRN")
	_, err = svc.Merge(ctx, other.ID, a.ID)
	require.NoError(t, err)
	assert.Contains(t, heard.since(), "deleted asset "+other.ID)
	require.NoError(t, svc.Delete(ctx, a.ID))
	assert.Equal(t, []string{"deleted asset " + a.ID}, heard.since())
}
