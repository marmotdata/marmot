package workloadidentity

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Mints are appended with their jti and never changed or removed, and the
// key set lives in system_secrets with the first replica's write kept.
func TestPostgresMintAuditIsAppendOnly(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	issuer := New("https://marmot.example.com", auth.NewPostgresRepository(pool), Options{Audit: PostgresAudit{DB: pool}})
	_, err := issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "warehouse", PipelineID: "7d0c", Operation: OperationTest, Audience: "https://grafana.example.com"})
	require.NoError(t, err)

	var subject, audience, operation, jti string
	require.NoError(t, pool.QueryRow(ctx, `SELECT subject, audience, operation, jti FROM workload_identity_mints`).Scan(&subject, &audience, &operation, &jti))
	assert.Equal(t, []string{"pipeline:warehouse", "https://grafana.example.com", OperationTest}, []string{subject, audience, operation})
	assert.NotEmpty(t, jti)

	_, err = pool.Exec(ctx, `UPDATE workload_identity_mints SET audience = 'x'`)
	require.ErrorContains(t, err, "append-only")
	_, err = pool.Exec(ctx, `DELETE FROM workload_identity_mints`)
	require.ErrorContains(t, err, "append-only")

	first, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	created, err := auth.NewPostgresRepository(pool).(interface {
		CreateSigningKey(ctx context.Context, key, value string) (bool, error)
	}).CreateSigningKey(ctx, keySetID, "{}")
	require.NoError(t, err)
	assert.False(t, created, "an existing key set is never overwritten by a create")
	later := New("https://marmot.example.com", auth.NewPostgresRepository(pool))
	later.now = func() time.Time { return time.Now().Add(time.Hour) }
	again, err := later.JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, kids(first), kids(again))
}
