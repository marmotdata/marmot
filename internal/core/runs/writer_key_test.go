package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Pipeline "p" running "alice/foo" and pipeline "p/alice" running "foo" once shared a writer key, so one could withdraw the other's contributions.
func TestWriterKeysOfACommunitySourceAndASlashedPipelineDiffer(t *testing.T) {
	t.Parallel()
	a := WriterKey("p", "alice/foo", "user:u1")
	b := WriterKey("p/alice", "foo", "user:u1")
	assert.NotEqual(t, a, b)
	assert.Equal(t, asset.WriterInfo{Kind: "pipeline", Pipeline: "p", Source: "alice/foo", PrincipalType: "user", PrincipalID: "u1"}, asset.ParseWriter(a))
	assert.Equal(t, asset.WriterInfo{Kind: "pipeline", Pipeline: "p/alice", Source: "foo", PrincipalType: "user", PrincipalID: "u1"}, asset.ParseWriter(b))
	// A core plugin's key is what it was before community plugins existed.
	assert.Equal(t, "run:shop/postgresql#schedule:1", WriterKey("shop", "postgresql", "schedule:1"))
	assert.Equal(t, asset.RoleCommunity, writerRole("alice/foo"))
}

// A contribution row written before this change, under the old key form, still parses, and the community source's row parses back to its ID, both read from the database.
func TestStoredWriterKeysParseInBothForms(t *testing.T) {
	t.Parallel()
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	svc := asset.NewService(asset.NewPostgresRepository(pool, recorderStub{}))
	name, mrnStr := "orders", "mrn://asset/table/postgresql/orders"
	created, err := svc.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrnStr, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "t", Writer: "run:shop/postgresql#schedule:1", Role: asset.RoleNative})
	require.NoError(t, err)
	_, err = svc.Contribute(ctx, created.ID, WriterKey("p", "alice/foo", "user:u1"), asset.RoleCommunity, asset.ContributionFields{}, true)
	require.NoError(t, err)

	contribs, err := svc.Contributions(ctx, created.ID)
	require.NoError(t, err)
	sources := map[string]string{}
	for _, c := range contribs {
		info := asset.ParseWriter(c.Writer)
		sources[info.Pipeline] = info.Source
	}
	assert.Equal(t, map[string]string{"shop": "postgresql", "p": "alice/foo"}, sources)
}
