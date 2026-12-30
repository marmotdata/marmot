package madetest_test

import (
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/answers/madetest"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// A catalogue is judged by what it was made to be, so what is stored has to be just that.
func TestCataloguesAreStoredAsMade(t *testing.T) {
	for _, c := range madetest.All(time.Now()) {
		t.Run(c.Name, func(t *testing.T) {
			require.NoError(t, madetest.Open(pgtest.TempDB(t)).Load(t.Context(), c))
		})
		t.Run(c.Name+" twin", func(t *testing.T) {
			require.NoError(t, madetest.Open(pgtest.TempDB(t)).Load(t.Context(), c.Twin()))
		})
	}
}
