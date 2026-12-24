package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The service looks the asset up first, so these are met when it goes in between.
func TestAWriteSaysThatItsAssetIsGone(t *testing.T) {
	repo := NewPostgresRepository(pgtest.TempDB(t), quietRecorder{})
	assert.ErrorIs(t, repo.UpsertContribution(t.Context(), Contribution{AssetID: "gone", Writer: "w", Role: RoleManual}), ErrNotFound)
	assert.ErrorIs(t, repo.ContributeTag(t.Context(), "gone", "x"), ErrNotFound)
	assert.ErrorIs(t, repo.AddTerms(t.Context(), "gone", []string{"any"}, "user", ""), ErrNotFound)
}
