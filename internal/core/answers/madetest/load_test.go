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
			require.NoError(t, madetest.Open(pgtest.TempDB(t)).Load(t.Context(), c.Twin(madetest.Reader)))
		})
	}
}

// What each viewer is told rests on what they hold, so a role that is seeded otherwise has to be seen here first.
func TestViewersHoldWhatTheShapeSays(t *testing.T) {
	s := madetest.Open(pgtest.TempDB(t))
	for v, want := range map[madetest.Viewer][3]bool{
		madetest.Reader: {true, false, false}, madetest.Member: {true, true, true}, madetest.Channel: {true, false, false},
		madetest.Admin: {true, true, true}, madetest.Keeper: {false, false, false}, madetest.Visitor: {false, false, false},
	} {
		p, err := s.Principal(t.Context(), v)
		require.NoError(t, err)
		require.Equal(t, want, [3]bool{p.HasPermission("assets", "view"), p.HasPermission("tasks", "view"), p.HasPermission("ingestion", "view")}, "%q", v)
	}
	visitor, err := s.Principal(t.Context(), madetest.Visitor)
	require.NoError(t, err)
	require.Equal(t, []string{"user"}, visitor.Roles(), "they hold it by the name of their role alone")
}
