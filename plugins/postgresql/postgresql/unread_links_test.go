package postgresql

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInTimeDoesNotWaitForAReaderThatCannotBeStopped(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	begun := time.Now()
	_, err := inTime(context.Background(), 20*time.Millisecond, func(context.Context) (int, error) { <-stuck; return 1, nil })
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(begun), 5*time.Second)

	got, err := inTime(context.Background(), time.Minute, func(context.Context) (int, error) { return 1, nil })
	require.NoError(t, err)
	assert.Equal(t, 1, got)

	broken := errors.New("no such column")
	_, err = inTime(context.Background(), time.Minute, func(context.Context) (int, error) { return 0, broken })
	require.ErrorIs(t, err, broken)

	over, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = inTime(over, time.Minute, func(context.Context) (int, error) { t.Error("read after the end of the run"); return 0, nil })
	require.ErrorIs(t, err, context.Canceled)
}

func TestViewsNotReadAreNamed(t *testing.T) {
	assert.Empty(t, viewsNotRead(nil))
	views := []unreadView{{"mrn://a", "shop.public.a"}, {"mrn://b", "shop.public.b"}, {"mrn://c", "shop.public.c"}, {"mrn://d", "shop.public.d"}, {"mrn://e", "shop.public.e"}, {"mrn://f", "shop.public.f"}}
	assert.Equal(t, []pluginsdk.NotRead{{Under: "mrn://a", Reason: "The SQL of the view shop.public.a took too long to read, so the columns it takes from other tables stay as they were."}}, viewsNotRead(views[:1]))
	assert.Equal(t, "The SQL of 2 views took too long to read, so the columns they take from other tables stay as they were: shop.public.a and shop.public.b.", viewsNotRead(views[:2])[1].Reason)
	all := viewsNotRead(views)
	require.Len(t, all, 6)
	assert.Equal(t, "mrn://f", all[5].Under)
	assert.Equal(t, "The SQL of 6 views took too long to read, so the columns they take from other tables stay as they were: shop.public.a, shop.public.b, shop.public.c, shop.public.d, shop.public.e and 1 more.", all[5].Reason)
}

func TestLinksNotReadNameEveryAssetThatHadThem(t *testing.T) {
	table, view := "mrn://table", "mrn://view"
	assets := []pluginsdk.Asset{{MRN: &table, Type: "Table"}, {MRN: &view, Type: "View"}}
	assert.Equal(t, []pluginsdk.NotRead{{Under: table, Reason: "The foreign keys of the database shop could not be read, so the links it had stay as they were: permission denied."}},
		linksNotRead(assets, "Table", "foreign keys", "shop", &pgconn.PgError{Message: "permission denied"}))
	assert.Len(t, linksNotRead(assets, "", "lineage", "shop", context.DeadlineExceeded), 2)
}

// A view whose SQL takes too long is linked to the tables PostgreSQL records for it, and the run has to name it so that the columns it had stay.
func TestAViewThatTakesTooLongIsNamed(t *testing.T) {
	const schema = "marmot_test_long_view"
	conn, raw, db := testDB(t, schema)
	_, err := conn.Exec(context.Background(), `CREATE TABLE `+schema+`.orders (id int); CREATE VIEW `+schema+`.recent AS SELECT id FROM `+schema+`.orders`)
	require.NoError(t, err)
	usual := viewLimit
	t.Cleanup(func() { viewLimit = usual })

	view := ""
	for _, limit := range []time.Duration{usual, time.Nanosecond} {
		viewLimit = limit
		s := &Source{}
		result, err := s.Discover(context.Background(), raw)
		require.NoError(t, err)
		view = assetMRN(s.config, "View", db, schema, "recent")
		linked, columns, named := false, false, false
		for _, e := range result.Lineage {
			if e.Type == "DEPENDS_ON" && e.Target == view {
				linked = linked || e.Source == assetMRN(s.config, "Table", db, schema, "orders")
				columns = columns || len(e.ColumnLineage) > 0
			}
		}
		for _, part := range result.NotRead {
			named = named || part.Under == view
		}
		assert.True(t, linked, "linked within %s", limit)
		assert.Equal(t, limit == usual, columns, "columns within %s", limit)
		assert.Equal(t, limit != usual, named, "named within %s", limit)
	}
}
