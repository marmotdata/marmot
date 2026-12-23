package evals

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// holds says why a truth is not the one to check answers against: it is of another business than the cases, or of another day than the model finds when it asks the database for the date. Days are in UTC, as a seed's are. Without a truth there is nothing to go stale.
func holds(truth *seeds.Truth, seedDir string, now time.Time) error {
	if truth == nil {
		return nil
	}
	if seedDir != "" && filepath.Base(filepath.Clean(seedDir)) != truth.Seed {
		return fmt.Errorf("the truth is of %s and the cases are of %s, whose figures have the same names", truth.Seed, filepath.Base(filepath.Clean(seedDir)))
	}
	if today := now.UTC().Format(time.DateOnly); today != truth.Day {
		return fmt.Errorf("the truth is of %s and today is %s: load the seed again", truth.Day, today)
	}
	return nil
}

func TestATruthHoldsForItsOwnBusinessAndDay(t *testing.T) {
	truth := &seeds.Truth{Seed: "laundry", Day: "2026-12-23"}
	last := time.Date(2026, 12, 23, 23, 59, 59, 0, time.UTC)
	require.NoError(t, holds(truth, "", last))
	require.NoError(t, holds(truth, "/anywhere/laundry/", last))
	require.NoError(t, holds(nil, "/anywhere/laundry", last))
	require.ErrorContains(t, holds(truth, "/anywhere/laundry", last.Add(time.Second)), "today is 2026-12-24")
	require.ErrorContains(t, holds(truth, "/anywhere/boathire", last), "the cases are of boathire")
	// Already tomorrow in Sydney, and still today for the seed
	require.NoError(t, holds(truth, "", last.In(time.FixedZone("Sydney", 11*3600))))
}
