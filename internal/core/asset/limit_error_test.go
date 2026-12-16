package asset

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// storageCapError stands in for the error a database that enforces a limit raises on insert.
type storageCapError struct{}

func (storageCapError) Error() string { return "ERROR: limit reached (SQLSTATE XX001)" }

func init() {
	limits.RegisterErrorMapper(func(err error) (*limits.ErrLimitExceeded, bool) {
		if errors.As(err, new(storageCapError)) {
			return &limits.ErrLimitExceeded{Resource: limits.ResourceAssets, Current: 3, Limit: 3}, true
		}
		return nil, false
	})
}

// cappedRepo refuses every insert the way a database enforcing a limit does.
type cappedRepo struct{ *PostgresRepository }

func (cappedRepo) Create(context.Context, *Asset) error {
	return fmt.Errorf("inserting asset: %w", storageCapError{})
}

// A limit the storage enforces comes back from Create as the limit error itself, so a run's item and every other caller show its plain message and not the storage detail.
func TestCreateReturnsTheLimitErrorStorageRaises(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(cappedRepo{NewPostgresRepository(db, quietRecorder{})})

	_, err := svc.Create(context.Background(), createInput("mrn://table/pg/orders", nil, RoleNative))
	le, ok := limits.AsLimitExceeded(err)
	require.True(t, ok, "want a limit error, got %v", err)
	assert.Equal(t, int64(3), le.Limit)
	assert.Equal(t, "You have reached the limit of 3 assets for this Marmot instance.", err.Error())
}
