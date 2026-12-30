package land

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// catalog is one that a test makes up.
type catalog struct {
	t     *testing.T
	db    *pgxpool.Pool
	event string
}

func newCatalog(t *testing.T) *catalog {
	t.Helper()
	t.Parallel()
	return &catalog{t: t, db: pgtest.TempDB(t)}
}

func (c *catalog) exec(sql string, args ...any) {
	c.t.Helper()
	_, err := c.db.Exec(c.t.Context(), sql, args...)
	require.NoError(c.t, err)
}

// add lists an asset, by its MRN without the scheme. Its id is that MRN too.
func (c *catalog) add(kind, provider, path, name string) string {
	c.t.Helper()
	m := strings.ToLower(kind) + "/" + strings.ToLower(provider) + "/" + path
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $2, 'mrn://asset/' || $1::text, $3, ARRAY[$4::text], 'test')`, m, name, kind, provider)
	return m
}

// tables lists the tables of a schema.
func (c *catalog) tables(schema string, names ...string) {
	c.t.Helper()
	for _, n := range names {
		c.add("Table", "PostgreSQL", schema+"."+strings.ToLower(n), n)
	}
}

func (c *catalog) link(from, kind, to string) {
	c.t.Helper()
	if c.event == "" {
		c.event = uuid.NewString()
		c.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'COMPLETE', '{}')`, c.event)
	}
	c.exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type) VALUES ($1, 'mrn://asset/' || $2::text, 'mrn://asset/' || $3::text, $4)`, c.event, from, to, kind)
}

func (c *catalog) unlink(from, to string) {
	c.t.Helper()
	c.exec(`DELETE FROM lineage_edges WHERE source_mrn = 'mrn://asset/' || $1::text AND target_mrn = 'mrn://asset/' || $2::text`, from, to)
}

func (c *catalog) product(name string, things ...string) string {
	c.t.Helper()
	id := uuid.NewString()
	c.exec(`INSERT INTO data_products (id, name) VALUES ($1, $2)`, id, name)
	for _, thing := range things {
		c.exec(`INSERT INTO data_product_memberships (data_product_id, asset_id, source) VALUES ($1, $2, 'manual')`, id, thing)
	}
	return id
}

func (c *catalog) refresh() {
	c.t.Helper()
	require.NoError(c.t, Refresh(c.t.Context(), c.db))
	c.sound()
}

// age has the first day of the land be over.
func (c *catalog) age() {
	c.t.Helper()
	c.exec(`UPDATE land_places SET first_at = now() - interval '2 days' WHERE parent_id IS NULL`)
}

// sound checks that every count is right and that everything a source lists is accounted for.
func (c *catalog) sound() {
	c.t.Helper()
	for what, sql := range map[string]string{
		"places that count wrong":          `SELECT p.name || ' ' || p.things FROM land_places p WHERE p.parent_id IS NOT NULL AND p.things <> (SELECT count(*) FROM land_members m WHERE m.place_id = p.id OR m.inner_id = p.id)`,
		"a land that counts wrong":         `SELECT p.things::text FROM land_places p WHERE p.parent_id IS NULL AND p.things <> (SELECT count(*) FROM land_members WHERE place_id IS NOT NULL OR rule <> 'holds')`,
		"places in another state":          `SELECT name FROM land_places WHERE state NOT IN ('live', 'divided', 'growing')`,
		"live places under two things":     `SELECT name FROM land_places WHERE state = 'live' AND parent_id IS NOT NULL AND things < 2 AND rung <> 'product'`,
		"things in a place that is gone":   `SELECT m.asset_id FROM land_members m JOIN land_places p ON p.id IN (m.place_id, m.inner_id) WHERE p.state <> 'live'`,
		"rows of things that are no more":  `SELECT asset_id FROM land_members WHERE asset_id NOT IN (SELECT id FROM assets)`,
		"changes that were not looked at":  `SELECT id::text FROM land_changed`,
		"inner places of another place":    `SELECT m.asset_id FROM land_members m JOIN land_places p ON p.id = m.inner_id WHERE p.parent_id <> m.place_id`,
		"things without a rule in a place": `SELECT asset_id FROM land_members WHERE (place_id IS NOT NULL AND rule = '') OR (inner_id IS NOT NULL AND inner_rule = '')`,
	} {
		var found []string
		rows, err := c.db.Query(context.Background(), sql)
		require.NoError(c.t, err)
		for rows.Next() {
			var s string
			require.NoError(c.t, rows.Scan(&s))
			found = append(found, s)
		}
		require.NoError(c.t, rows.Err())
		require.Empty(c.t, found, what)
	}
}

type at struct{ place, inner, rule string }

// lies tells by asset id where things lie, by the names of the places.
func (c *catalog) lies() map[string]at {
	c.t.Helper()
	rows, err := c.db.Query(c.t.Context(), `SELECT m.asset_id, COALESCE(p.name, ''), COALESCE(i.name, ''), m.rule FROM land_members m LEFT JOIN land_places p ON p.id = m.place_id LEFT JOIN land_places i ON i.id = m.inner_id`)
	require.NoError(c.t, err)
	defer rows.Close()
	out := map[string]at{}
	for rows.Next() {
		var id string
		var a at
		require.NoError(c.t, rows.Scan(&id, &a.place, &a.inner, &a.rule))
		out[id] = a
	}
	require.NoError(c.t, rows.Err())
	return out
}

// ids are the ids of the live places by name.
func (c *catalog) ids() map[string]string {
	c.t.Helper()
	rows, err := c.db.Query(c.t.Context(), `SELECT id::text, name FROM land_places WHERE state = 'live' AND parent_id = (SELECT id FROM land_places WHERE parent_id IS NULL)`)
	require.NoError(c.t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		require.NoError(c.t, rows.Scan(&id, &name))
		out[name] = id
	}
	return out
}

// places are the names of the places of an overview with how many things each has.
func sizes(places []Place) map[string]int {
	out := map[string]int{}
	for _, p := range places {
		out[p.Name] = p.Things
	}
	return out
}

func (c *catalog) overview() *Overview {
	c.t.Helper()
	o, err := NewStore(c.db, everything{}).Overview(c.t.Context(), nil)
	require.NoError(c.t, err)
	return o
}

type everything struct{}

func (everything) SeesEverything(context.Context, auth.Principal) (bool, error) { return true, nil }
func (everything) Sees(context.Context, auth.Principal, []string) (map[string]bool, error) {
	panic("not asked")
}

// partly sees all but some.
type partly struct{ hidden []string }

func (partly) SeesEverything(context.Context, auth.Principal) (bool, error) { return false, nil }
func (p partly) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = !slices.Contains(p.hidden, id)
	}
	return out, nil
}
