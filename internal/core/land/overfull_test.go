package land

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// many lists tables of a schema, n for each word.
func (c *catalog) many(provider, schema string, n int, words ...string) {
	c.t.Helper()
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT m, w || '_' || i, 'mrn://asset/' || m, 'Table', ARRAY[$1::text], 'test' FROM (SELECT w, i, 'table/' || lower($1::text) || '/' || $2::text || '.' || w || '_' || i m FROM unnest($3::text[]) w, generate_series(1, $4::int) i) t`, provider, schema, words, n)
}

// tools lists three things each of seven small tools.
func (c *catalog) tools() {
	c.t.Helper()
	for i := range 7 {
		c.many(fmt.Sprintf("Tool%c", 'A'+i), "x", 3, "thing")
	}
}

func (c *catalog) tops() map[string]int {
	c.t.Helper()
	return sizes(c.overview().Places)
}

func TestAPlaceWithMoreThanHalfOfAllIsOpenedUp(t *testing.T) {
	t.Run("by the containers in it", func(t *testing.T) {
		c := newCatalog(t)
		c.tools()
		c.many("PostgreSQL", "shop.orders", 20, "a", "b")
		c.many("PostgreSQL", "shop.people", 10, "a", "b")
		c.many("PostgreSQL", "shop.stock", 10, "a", "b")
		// Two things make no place, so they keep the name of what they are in
		c.many("PostgreSQL", "shop.tiny", 2, "a")
		c.many("PostgreSQL", "shop.small", 2, "a")
		c.refresh()
		tops := c.tops()
		require.Equal(t, 40, tops["orders"])
		require.Equal(t, 20, tops["people"])
		require.Equal(t, 20, tops["stock"])
		require.Equal(t, 4, tops["shop"])
		require.NotContains(t, tops, "PostgreSQL")
		require.Len(t, tops, 11)
	})
	t.Run("and by words where one of them is overfull as well", func(t *testing.T) {
		c := newCatalog(t)
		c.tools()
		c.many("PostgreSQL", "shop.public", 20, "order", "user", "bill", "cart", "ship")
		c.many("PostgreSQL", "shop.public", 1, "quilt", "zebra", "yacht")
		c.many("PostgreSQL", "shop.stock", 5, "a", "b")
		c.refresh()
		tops := c.tops()
		for _, word := range []string{"order", "user", "bill", "cart", "ship"} {
			require.Equal(t, 20, tops[word], word)
		}
		require.Equal(t, 10, tops["stock"])
		require.Equal(t, 3, tops["public"], "what no word places keeps the name")
		require.Zero(t, c.overview().Unsorted)
		require.Len(t, tops, 14)
		// What comes later goes by the same way
		c.many("PostgreSQL", "shop.public", 3, "cart2", "visit")
		c.many("PostgreSQL", "shop.public", 1, "walnut")
		c.refresh()
		tops = c.tops()
		require.Equal(t, 23, tops["cart"])
		require.Equal(t, 3, tops["visit"])
		require.Equal(t, 4, tops["public"])
	})
	t.Run("and not when that only gives it another name", func(t *testing.T) {
		c := newCatalog(t)
		c.tools()
		c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 't' || i, n, 'mrn://asset/table/postgresql/shop.public.' || n, 'Table', '{PostgreSQL}', 'test' FROM (SELECT i, translate(i::text, '0123456789', 'bcdfghjklm') || 'x' n FROM generate_series(100, 160) i) t`)
		c.refresh()
		require.Equal(t, 61, c.tops()["PostgreSQL"], "%v", c.tops())
	})
}

func TestALandIsLaidOutAgainOnlyWhenASourceComes(t *testing.T) {
	c := newCatalog(t)
	for _, schema := range []string{"one", "two", "three", "four", "five", "six"} {
		c.many("PostgreSQL", "shop."+schema, 12, "a")
	}
	c.many("PostgreSQL", "shop.six", 12, "bb", "cc", "dd", "ee")
	c.refresh()
	c.age()
	before := c.ids()
	require.Len(t, before, 6)
	// One that only grows stays as it is
	for i := range 10 {
		c.many("PostgreSQL", "shop.six", 12, strings.Repeat("g", i+3))
	}
	c.refresh()
	require.Equal(t, before, c.ids())
	require.Greater(t, c.tops()["six"]*2, c.overview().Things)

	// A small source comes, and that is when it's opened
	c.many("Kafka", "x", 4, "topic")
	c.refresh()
	tops := c.tops()
	require.Equal(t, 12, tops["bb"], "%v", tops)
	require.Equal(t, 12, tops["ggg"])
	require.Equal(t, 12, tops["six"], "what no word places keeps the name")
	after := c.ids()
	for _, name := range []string{"one", "two", "three", "four", "five"} {
		require.Equal(t, before[name], after[name], "%s keeps its id", name)
	}

	// And it isn't laid out again and again
	at := func() (s string) {
		require.NoError(t, c.db.QueryRow(t.Context(), `SELECT laid_at::text FROM land_places WHERE parent_id IS NULL`).Scan(&s))
		return s
	}
	laid := at()
	c.many("PostgreSQL", "shop.six", 1, "zz")
	c.refresh()
	require.Equal(t, laid, at())
}

func TestALargeSourceThatComesInPiecesIsOpened(t *testing.T) {
	c := newCatalog(t)
	for _, provider := range []string{"Kafka", "Redis", "MySQL", "SQLite", "MongoDB"} {
		c.many(provider, "x", 12, "thing")
	}
	c.refresh()
	require.Len(t, c.ids(), 5)
	for i := range 6 {
		c.many("PostgreSQL", fmt.Sprintf("shop.s%d", i), 40, "a")
		c.refresh()
	}
	tops := c.tops()
	require.NotContains(t, tops, "PostgreSQL", "%v", tops)
	require.Equal(t, 40, tops["s5"], "%v", tops)
}

func TestTheOrderInWhichTheFirstSourcesComeDoesNotLast(t *testing.T) {
	t.Parallel()
	came := func(order ...int) map[string]int {
		c := &catalog{t: t, db: pgtest.TempDB(t)}
		sources := []func(){
			func() {
				for _, schema := range []string{"one", "two", "three", "four"} {
					c.many("PostgreSQL", "shop."+schema, 15, "a")
				}
			},
			func() { c.many("Kafka", "x", 40, "order", "user", "bill", "cart") },
			func() {
				for i := range 8 {
					c.many("MySQL", fmt.Sprintf("web.s%d", i), 60, "a")
				}
			},
		}
		for _, i := range order {
			sources[i]()
			c.refresh()
		}
		return c.tops()
	}
	first := came(0, 1, 2)
	require.Contains(t, first, "s7")
	require.Equal(t, first, came(1, 0, 2))
}
