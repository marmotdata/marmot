package webaddresses

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type catalog struct {
	t  *testing.T
	db *pgxpool.Pool
	r  *Reader
}

func newCatalog(t *testing.T) *catalog {
	t.Helper()
	db := pgtest.TempDB(t)
	r, err := NewReader(db, []byte("a secret of the server"))
	require.NoError(t, err)
	return &catalog{t: t, db: db, r: r}
}

func (c *catalog) exec(sql string, args ...any) {
	c.t.Helper()
	_, err := c.db.Exec(c.t.Context(), sql, args...)
	require.NoError(c.t, err)
}

func (c *catalog) run() {
	c.t.Helper()
	require.NoError(c.t, c.r.Run(c.t.Context()))
}

// add lists an asset, whose id is what is given and whose MRN ends with it.
func (c *catalog) add(id, description, metadata, links string) {
	c.t.Helper()
	c.exec(`INSERT INTO assets (id, name, mrn, type, created_by, description, metadata, external_links) VALUES ($1::text, 'A thing', 'mrn://asset/ticket/x/' || $1::text, 'Ticket', 'test', $2, $3::text::jsonb, $4::text::jsonb)`, id, description, metadata, links)
}

func (c *catalog) document(id, source, content string) {
	c.t.Helper()
	c.exec(`INSERT INTO documentation (mrn, source, content) VALUES ('mrn://asset/ticket/x/' || $1::text, $2, $3)`, id, source, content)
}

func (c *catalog) page(id, content string) {
	c.t.Helper()
	c.exec(`INSERT INTO doc_pages (entity_type, entity_id, title, content) VALUES ('asset', 'mrn://asset/ticket/x/' || $1::text, 'A page', $2)`, id, content)
}

// hosts are the hosts each asset points at.
func (c *catalog) hosts(id string) []string {
	c.t.Helper()
	hosts := []string{}
	require.NoError(c.t, c.db.QueryRow(c.t.Context(), `SELECT COALESCE(array_agg(DISTINCT host ORDER BY host), '{}') FROM asset_web_addresses WHERE asset_id = $1`, id).Scan(&hosts))
	return hosts
}

func (c *catalog) number(sql string) int {
	c.t.Helper()
	var n int
	require.NoError(c.t, c.db.QueryRow(c.t.Context(), sql).Scan(&n))
	return n
}

type counted struct{ things, addresses int }

// places are the counts by host and the first parts of the path, of those parts that are asked for by name.
func (c *catalog) places(things, addresses int, parts ...string) map[string]counted {
	c.t.Helper()
	named := map[int64]string{0: ""}
	for _, p := range parts {
		named[c.r.PathPart(p)] = p
	}
	found, err := c.r.Places(c.t.Context(), things, addresses)
	require.NoError(c.t, err)
	out := map[string]counted{}
	for _, p := range found {
		name := p.Host
		for i, part := range []int64{p.First, p.Second} {
			if i < p.Depth {
				known, ok := named[part]
				if !ok {
					known = "?"
				}
				name += "/" + known
			}
		}
		if strings.Contains(name, "?") {
			n := 1
			for ; out[name+fmt.Sprint(n)] != (counted{}); n++ {
			}
			name += fmt.Sprint(n)
		}
		out[name] = counted{p.Things, p.Addresses}
	}
	return out
}

// company fills in a made company of tickets and pages. Its truth, written before any of the code was run: 340 tickets name 212 documents of one place, in every way a text is stored. The rest are traps, which a count has to tell apart: a footer on 5,000 pages, 24 tickets at 24 files, one page with 50 links, 300 links over 150 accounts, a product named by 500 pages without an address, and help pages on the host of a tool that 26 tickets do point into.
func (c *catalog) company() {
	c.t.Helper()
	c.exec(`
		CREATE TEMP TABLE made AS
		SELECT 'ops-' || n AS id, 'https://docs.example.com/document/d/doc' || n % 212 || (ARRAY['', '/', '?usp=sharing', '#heading=h.1'])[1 + n % 4] AS address, n % 6 AS way FROM generate_series(1, 340) n`)
	c.exec(`
		INSERT INTO assets (id, name, mrn, type, created_by, description, user_description, metadata, external_links)
		SELECT id, 'Ticket ' || id, 'mrn://asset/ticket/tracker/' || id, 'Ticket', 'test',
			CASE WHEN way = 0 THEN 'As agreed in ' || address || '.' ELSE 'No plan yet' END,
			CASE WHEN way = 1 THEN 'See [the plan](' || address || ')' END,
			jsonb_build_object('url', 'https://tracker.example.net/browse/' || id) || CASE WHEN way = 2 THEN jsonb_build_object('custom', jsonb_build_object('plan', address)) ELSE '{}' END,
			jsonb_build_array(jsonb_build_object('name', 'Tracker', 'url', 'https://tracker.example.net/browse/' || id)) || CASE WHEN way = 3 THEN jsonb_build_array(jsonb_build_object('name', 'Plan', 'url', address)) ELSE '[]' END
		FROM made`)
	c.exec(`INSERT INTO documentation (mrn, source, content) SELECT 'mrn://asset/ticket/tracker/' || id, 'run:x', E'# Notes\n\n<' || address || '|the plan>' FROM made WHERE way = 4`)
	c.exec(`INSERT INTO doc_pages (entity_type, entity_id, title, content) SELECT 'asset', 'mrn://asset/ticket/tracker/' || id, 'Notes', 'The plan: ' || address FROM made WHERE way = 5`)
	c.exec(`
		INSERT INTO assets (id, name, mrn, type, created_by, description)
		SELECT kind || '-' || n, kind || ' ' || n, 'mrn://asset/page/wiki/' || kind || '-' || n, 'Page', 'test', said FROM (
			SELECT 'footer' AS kind, n, 'Page ' || n || '. © https://www.example.io/legal/' AS said FROM generate_series(1, 5000) n
			UNION ALL SELECT 'file', n, 'https://files.example.com/f/' || n FROM generate_series(1, 24) n
			UNION ALL SELECT 'index', 1, string_agg('https://boards.example.com/b/' || n, ' ') FROM generate_series(1, 50) n
			UNION ALL SELECT 'code', n, 'https://code.example.org/account' || n % 150 || '/project' || n FROM generate_series(1, 300) n
			UNION ALL SELECT 'named', n, 'We keep it in Example Docs, at docs.example.com' FROM generate_series(1, 500) n
			UNION ALL SELECT 'help', n, 'How to: https://issues.example.app/docs/topic' || n FROM generate_series(1, 40) n
			UNION ALL SELECT 'bug', n, 'Follows https://issues.example.app/acme/issue/A-' || n FROM generate_series(1, 26) n) x`)
}

// companyTruth is what the company points at, by the bar of 25 things and 5 addresses.
var companyTruth = map[string]counted{
	"docs.example.com":              {340, 212},
	"docs.example.com/document":     {340, 212},
	"docs.example.com/document/d":   {340, 212},
	"code.example.org":              {300, 300},
	"issues.example.app":            {66, 66},
	"issues.example.app/docs":       {40, 40},
	"issues.example.app/acme":       {26, 26},
	"issues.example.app/acme/issue": {26, 26},
}

var companyParts = []string{"document", "d", "docs", "acme", "issue", "legal", "f", "b"}

func TestACompanyIsCountedAsItIs(t *testing.T) {
	t.Parallel()
	c := newCatalog(t)
	c.company()
	places, err := c.r.Places(t.Context(), 1, 1)
	require.NoError(t, err)
	assert.Empty(t, places, "nothing is told before what is stored is read")
	c.run()

	assert.Equal(t, companyTruth, c.places(25, 5, companyParts...))
	// Any other bar can be laid on the same counts
	all := c.places(1, 1, companyParts...)
	for place, want := range map[string]counted{
		"example.io": {5000, 1}, "example.io/legal": {5000, 1}, "files.example.com": {24, 24}, "files.example.com/f": {24, 24}, "boards.example.com": {1, 50}, "boards.example.com/b": {1, 50}, "docs.example.com": {340, 212},
	} {
		assert.Equal(t, want, all[place], place)
	}
	assert.NotContains(t, all, "tracker.example.net", "where the tickets are themselves")
	for place, n := range all {
		if strings.HasPrefix(place, "code.example.org/") {
			assert.LessOrEqual(t, n.things, 2, place)
		}
	}
	assert.Contains(t, c.places(24, 24, companyParts...), "files.example.com")
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses WHERE asset_id LIKE 'named-%'`))
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses_waits`))
}

func TestWhatIsStoredAlreadyIsReadFromWhereItStopped(t *testing.T) {
	t.Parallel()
	c := newCatalog(t)
	c.company()
	c.exec(`TRUNCATE asset_web_addresses_waits`)
	more, err := c.r.fill(t.Context())
	require.NoError(t, err)
	assert.True(t, more)
	first := c.number(`SELECT count(*) FROM assets WHERE id <= (SELECT value->>'after' FROM instance_settings WHERE key = 'web_addresses.filled')`)
	assert.Equal(t, assetsAtOnce, first)
	c.exec(`UPDATE assets SET description = '' WHERE id = (SELECT min(id) FROM assets)`)
	c.exec(`TRUNCATE asset_web_addresses_waits`)

	again, err := NewReader(c.db, []byte("a secret of the server"))
	require.NoError(t, err)
	c.r = again
	c.run()
	assert.Equal(t, companyTruth["docs.example.com"], c.places(25, 5)["docs.example.com"])
	assert.Equal(t, 1, c.number(`SELECT count(*) FROM asset_web_addresses WHERE asset_id = (SELECT min(id) FROM assets)`), "what was read before isn't read again")

	// Under another key the old hashes mean nothing, so all is read anew
	c.r, err = NewReader(c.db, []byte("another secret"))
	require.NoError(t, err)
	assert.Empty(t, c.places(1, 1))
	c.run()
	assert.Equal(t, companyTruth["docs.example.com"], c.places(25, 5)["docs.example.com"])
	assert.Equal(t, companyTruth["docs.example.com/document/d"], c.places(25, 5, "document", "d")["docs.example.com/document/d"])
}

func TestWhatPointsNowhereAnyMoreGoes(t *testing.T) {
	t.Parallel()
	c := newCatalog(t)
	c.add("a", "https://one.example.com/a and https://two.example.com/a", `{"see": "https://three.example.com/a"}`, `[{"name": "Four", "url": "https://four.example.com/plan"}]`)
	c.add("b", "", "{}", "[]")
	c.document("a", "s", "https://five.example.com/a")
	c.page("a", "https://six.example.com/a")
	c.run()
	assert.Equal(t, []string{"five.example.com", "four.example.com", "one.example.com", "six.example.com", "three.example.com", "two.example.com"}, c.hosts("a"))

	c.exec(`UPDATE assets SET description = 'https://two.example.com/a', metadata = '{}', external_links = '[]' WHERE id = 'a'`)
	c.exec(`UPDATE documentation SET mrn = 'mrn://asset/ticket/x/b'`)
	c.run()
	assert.Equal(t, []string{"six.example.com", "two.example.com"}, c.hosts("a"))
	assert.Equal(t, []string{"five.example.com"}, c.hosts("b"))
	c.exec(`UPDATE doc_pages SET content = 'Nothing'`)
	c.exec(`DELETE FROM documentation`)
	c.run()
	assert.Equal(t, []string{"two.example.com"}, c.hosts("a"))
	assert.Empty(t, c.hosts("b"))
	c.page("a", "https://six.example.com/b")
	c.run()
	assert.Equal(t, []string{"six.example.com", "two.example.com"}, c.hosts("a"))
	c.exec(`DELETE FROM doc_pages`)
	c.run()
	assert.Equal(t, []string{"two.example.com"}, c.hosts("a"))
	// With the asset they go in the same moment, and a change that still waits brings nothing back
	c.exec(`UPDATE assets SET description = 'https://one.example.com/a' WHERE id = 'a'`)
	c.exec(`DELETE FROM assets WHERE id = 'a'`)
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses`))
	c.run()
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses`))
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses_waits`))
}

func TestOnlyChangedTextsAreReadAgain(t *testing.T) {
	t.Parallel()
	c := newCatalog(t)
	c.add("a", "https://one.example.com/a", `{"n": 1}`, "[]")
	c.document("a", "s", "text")
	c.page("a", "text")
	c.run()
	c.exec(`UPDATE assets SET description = 'https://one.example.com/a', metadata = '{"n": 1}', external_links = '[]', tags = '{x}', updated_at = now(), last_sync_at = now()`)
	c.exec(`INSERT INTO documentation (mrn, source, content) VALUES ('mrn://asset/ticket/x/a', 's', 'text') ON CONFLICT (mrn, source) DO UPDATE SET content = EXCLUDED.content, updated_at = now()`)
	c.exec(`UPDATE doc_pages SET position = 4, title = 'Other'`)
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses_waits`))
}

// A run or a merge may hold an asset for long, and neither it nor the reader waits for the other.
func TestAnAssetSomebodyHoldsIsReadLater(t *testing.T) {
	t.Parallel()
	c := newCatalog(t)
	c.add("a", "https://one.example.com/a", "{}", "[]")
	c.add("b", "https://two.example.com/a", "{}", "[]")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tx, err := c.db.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = 'a' FOR UPDATE`)
	require.NoError(t, err)
	require.NoError(t, c.r.Run(ctx))
	assert.Empty(t, c.hosts("a"))
	assert.Equal(t, []string{"two.example.com"}, c.hosts("b"))
	require.NoError(t, tx.Rollback(ctx))
	c.run()
	assert.Equal(t, []string{"one.example.com"}, c.hosts("a"))
	assert.Zero(t, c.number(`SELECT count(*) FROM asset_web_addresses_waits`))
}

// An asset counts once at each place, however many of its addresses are there and whichever of them go.
func TestAnAssetCountsOnceAtEachPlace(t *testing.T) {
	t.Parallel()
	c := newCatalog(t)
	c.add("a", "https://one.example.com/x/y/1 https://one.example.com/x/y/2 https://one.example.com/x/z/1 https://one.example.com/w https://one.example.com", "{}", "[]")
	c.add("b", "https://one.example.com/x/y/2 https://two.example.com/x/y", "{}", "[]")
	c.run()
	parts := []string{"w", "x", "y", "z"}
	assert.Equal(t, map[string]counted{
		"one.example.com": {2, 5}, "one.example.com/x": {2, 3}, "one.example.com/x/y": {2, 2}, "one.example.com/x/z": {1, 1}, "one.example.com/w": {1, 1}, "one.example.com/w/": {1, 1}, "one.example.com/": {1, 1}, "one.example.com//": {1, 1},
		"two.example.com": {1, 1}, "two.example.com/x": {1, 1}, "two.example.com/x/y": {1, 1},
	}, c.places(1, 1, parts...))
	for _, left := range []string{"https://one.example.com/x/y/1 https://one.example.com/x/y/2 https://one.example.com/x/z/1", "https://one.example.com/x/y/2 https://one.example.com/x/z/1", "https://one.example.com/x/z/1"} {
		c.exec(`UPDATE assets SET description = $1 WHERE id = 'a'`, left)
		c.run()
		n := len(strings.Fields(left))
		assert.Equal(t, counted{2, max(2, n)}, c.places(1, 1, parts...)["one.example.com"], left)
		assert.Equal(t, counted{2, max(2, n)}, c.places(1, 1, parts...)["one.example.com/x"], left)
		assert.Equal(t, c.number(`SELECT count(*) FROM (SELECT DISTINCT asset_id, host FROM asset_web_addresses) x`), c.number(`SELECT count(*) FROM asset_web_addresses WHERE repeats = 0`))
		assert.Equal(t, c.number(`SELECT count(*) FROM (SELECT DISTINCT asset_id, host, first, second FROM asset_web_addresses) x`), c.number(`SELECT count(*) FROM asset_web_addresses WHERE repeats <= 2`))
	}
}
