// Package joinwitness finds joins in the SQL the catalogue already holds: dbt models, views and what dashboards run. It asks no source and no model, and stores nothing.
package joinwitness

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
	"github.com/marmotdata/marmot/internal/fault"
)

const (
	// maxTexts is how many assets with SQL are read for one source, the newest, and maxLength how many bytes one's SQL may have.
	maxTexts  = 20_000
	maxLength = 200_000
	// maxPlaces is how many places are given for one join, the newest.
	maxPlaces = 3
	// maxName is how much of a name is told.
	maxName = 100
	// maxGivenUp is how many texts are given up on before the rest is left out.
	maxGivenUp = 3
)

// Finder reads the catalogue's SQL.
type Finder struct {
	db *pgxpool.Pool
	// each is how long one text may take to read, and all how long those of a source may.
	each, all time.Duration
}

// New returns a Finder over the catalogue in db.
func New(db *pgxpool.Pool) *Finder { return &Finder{db: db, each: 2 * time.Second, all: time.Minute} }

// text is the SQL of one asset and what the catalogue knows of it.
type text struct {
	id, name, kind, provider, schema, sql string
	at                                    time.Time
	// linked are the tables asked for that lineage ties it to, and others the MRNs of the other tables and views it reads.
	linked, others []string
	// makes are the MRNs of the table or view it is or builds.
	makes []string
}

// texts are the assets with SQL that lineage ties to one of the tables, and whose SQL a pipeline's run sent. SQL that came through the API, a chat or a person's edit is left out, since a model may have written it. So is a dbt model that was only parsed: it still has its macros, which may add a join or change one.
const texts = `
WITH tables AS (
	SELECT id, mrn FROM assets WHERE id = ANY($1) AND mrn IS NOT NULL
), ties AS (
	SELECT e.target_mrn AS mrn, t.id FROM tables t JOIN lineage_edges e ON e.source_mrn = t.mrn WHERE COALESCE(e.type, '') <> 'CONTAINS'
	UNION
	SELECT e.source_mrn, t.id FROM tables t JOIN lineage_edges e ON e.target_mrn = t.mrn WHERE e.type = 'CREATES'
), tied AS (
	SELECT mrn, array_agg(id) AS ids FROM ties GROUP BY mrn
)
SELECT a.id, COALESCE(a.name, ''), a.type, COALESCE(a.providers[1], ''), COALESCE(a.metadata->>'schema', ''), a.query, c.last_seen_at, tied.ids,
	ARRAY(SELECT DISTINCT o.mrn FROM lineage_edges e JOIN assets o ON o.mrn = e.source_mrn
		WHERE e.target_mrn = a.mrn AND COALESCE(e.type, '') <> 'CONTAINS' AND e.source_mrn NOT IN (SELECT mrn FROM tables) AND o.type ~* 'table|view'),
	array_prepend(a.mrn, ARRAY(SELECT e.target_mrn FROM lineage_edges e WHERE e.source_mrn = a.mrn AND e.type = 'CREATES'))
FROM tied
JOIN assets a ON a.mrn = tied.mrn
JOIN LATERAL (
	SELECT max(last_seen_at) AS last_seen_at FROM asset_contributions
	WHERE asset_id = a.id AND writer LIKE 'run:%' AND role IN ('native', 'federated', 'community') AND fields->>'query' = a.query
) c ON c.last_seen_at IS NOT NULL
WHERE NOT a.is_stub AND lower(a.query_language) = 'sql' AND octet_length(a.query) BETWEEN 1 AND $2
	AND NOT (lower(a.providers[1]) = 'dbt' AND a.query ~ '\{[{%#]')
	AND NOT EXISTS (SELECT FROM asset_facts g WHERE g.asset_id = a.id AND g.kind = 'unread' AND g.fact->>'print' = md5(a.query))
ORDER BY c.last_seen_at DESC, a.id LIMIT $3`

// JoinsSeen lists the pairs of columns put equal in SQL the catalogue already has, for the tables of one source, whose IDs are those of their assets. Each join comes with the newest places it was seen in, one for each definition however often that was copied, where a dbt model and the view it builds are one. An error says nothing of the joins, and an empty list that there are none. The oldest SQL is left out where there is too much of it to read in time.
func (f *Finder) JoinsSeen(ctx context.Context, tables []sqlwitness.Table) ([]joinfinder.Seen, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.ID
	}
	dialect, err := f.dialect(ctx, ids)
	if err != nil {
		return nil, err
	}
	rows, err := f.db.Query(ctx, texts, ids, maxLength, maxTexts)
	if err != nil {
		return nil, fmt.Errorf("listing the catalogue's SQL: %w", err)
	}
	defer rows.Close()
	byID := map[string]sqlwitness.Table{}
	for _, t := range tables {
		byID[t.ID] = t
	}
	reading, stop := context.WithTimeout(ctx, f.all)
	defer stop()
	names := wholeNames(tables)
	found := joins{}
	count, givenUp := 0, 0
	// One text at a time, as they may be large together
	for givenUp < maxGivenUp && reading.Err() == nil && rows.Next() {
		count++
		var t text
		if err := rows.Scan(&t.id, &t.name, &t.kind, &t.provider, &t.schema, &t.sql, &t.at, &t.linked, &t.others, &t.makes); err != nil {
			return nil, fmt.Errorf("reading the catalogue's SQL: %w", err)
		}
		each, enough := context.WithTimeout(reading, f.each)
		var said []sqlwitness.Said
		err := fault.Try(fault.About{"asset_id": t.id}, "Reading the SQL of an asset for its joins failed", func() (err error) {
			said, err = t.read(each, names, byID, dialect)
			return err
		})
		enough()
		if err != nil {
			if reading.Err() != nil {
				break
			}
			givenUp++
			if err := f.giveUp(ctx, t); err != nil {
				return nil, err
			}
			continue
		}
		for _, s := range said {
			for _, j := range s.Joins {
				if !j.More {
					found.add(s.Text, j, t)
				}
			}
		}
	}
	rows.Close()
	if err := cmp.Or(ctx.Err(), rows.Err()); err != nil {
		return nil, fmt.Errorf("reading the catalogue's SQL: %w", err)
	}
	if reading.Err() != nil || givenUp == maxGivenUp || count == maxTexts {
		log.Warn().Int("texts", count).Msg("A source has more SQL in the catalogue than is read for its joins, so the oldest was left out")
	}
	return found.list(), nil
}

// giveUp notes that a text could not be read or took too long, so that it is not read again until it changes or the note is as old as facts get.
func (f *Finder) giveUp(ctx context.Context, t text) error {
	log.Warn().Str("asset_id", t.id).Msg("The SQL of an asset could not be read for its joins, or took too long")
	_, err := f.db.Exec(ctx, `
		INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) SELECT id, 'query', 'unread', jsonb_build_object('print', md5($2::text)), '' FROM assets WHERE id = $1
		ON CONFLICT (asset_id, schema_name, field_path, kind, source) DO UPDATE SET fact = EXCLUDED.fact, measured_at = NOW()`, t.id, t.sql)
	if err != nil {
		return fmt.Errorf("noting that SQL could not be read: %w", err)
	}
	return nil
}

// dialects are what the providers of tables write, where it is not what they all share.
var dialects = map[string]sqlwitness.Dialect{
	"postgresql": sqlwitness.PostgreSQL, "redshift": sqlwitness.PostgreSQL, "cockroachdb": sqlwitness.PostgreSQL, "alloydb": sqlwitness.PostgreSQL,
	"timescaledb": sqlwitness.PostgreSQL, "risingwave": sqlwitness.PostgreSQL, "materialize": sqlwitness.PostgreSQL, "questdb": sqlwitness.PostgreSQL,
	"mysql": sqlwitness.MySQL, "mariadb": sqlwitness.MySQL, "singlestore": sqlwitness.MySQL, "doris": sqlwitness.MySQL, "starrocks": sqlwitness.MySQL,
	"bigquery": sqlwitness.BigQuery, "snowflake": sqlwitness.Snowflake,
	"sql server": sqlwitness.SQLServer, "azure synapse": sqlwitness.SQLServer, "microsoft fabric": sqlwitness.SQLServer, "fabric": sqlwitness.SQLServer,
	"trino": sqlwitness.Trino, "presto": sqlwitness.Trino, "athena": sqlwitness.Trino,
}

// dialect is how SQL about the tables is written, by the system they are in. A tool that asks a database writes as that does, whatever the tool calls it.
func (f *Finder) dialect(ctx context.Context, ids []string) (sqlwitness.Dialect, error) {
	var provider string
	err := f.db.QueryRow(ctx, `SELECT COALESCE(mode() WITHIN GROUP (ORDER BY lower(providers[1])), '') FROM assets WHERE id = ANY($1)`, ids).Scan(&provider)
	if err != nil {
		return "", fmt.Errorf("asking what system the tables are in: %w", err)
	}
	return dialects[provider], nil
}

// python is how a dbt model in Python starts, which dbt's manifest does not tell from SQL.
var python = regexp.MustCompile(`(?m)^\s*(?:async\s+)?def\s+model\s*\(`)

func (t text) dbt() bool { return strings.EqualFold(t.provider, "dbt") }

// read is what the text says, or an error when ctx is done before it is read. whole is what its names mean where they are whole, and byID the tables that are asked for.
func (t text) read(ctx context.Context, whole *sqlwitness.Catalogue, byID map[string]sqlwitness.Table, dialect sqlwitness.Dialect) ([]sqlwitness.Said, error) {
	catalogues := []*sqlwitness.Catalogue{t.known(byID)}
	if t.dbt() {
		if python.MatchString(t.sql) {
			return nil, nil
		}
		// Its lineage may leave tables out, but what it compiles has whole names
		catalogues = append(catalogues, whole)
	}
	var out []sqlwitness.Said
	for _, c := range catalogues {
		reading, err := c.ReadContext(ctx, t.sql, dialect, sqlwitness.Place{})
		if err != nil {
			return nil, err
		}
		out = append(out, reading.Said...)
	}
	return out, nil
}

// known are the tables a name in the text may mean: those lineage ties it to and, without their columns, the others it reads, so that a name either may have means neither.
func (t text) known(byID map[string]sqlwitness.Table) *sqlwitness.Catalogue {
	var tables []sqlwitness.Table
	for _, id := range t.linked {
		tables = append(tables, byID[id])
	}
	for _, other := range t.others {
		if m, err := mrn.ParseMRN(other); err == nil {
			tables = append(tables, sqlwitness.Table{ID: other, Path: m.Path()})
		}
	}
	return sqlwitness.NewCatalogue(tables)
}

// wholeNames is a catalogue in which only a table's whole name means it. Each has a double in a database that no text can name, so that a shorter name could be either.
func wholeNames(tables []sqlwitness.Table) *sqlwitness.Catalogue {
	all := slices.Clone(tables)
	for _, t := range tables {
		if len(t.Path) > 1 {
			all = append(all, sqlwitness.Table{Path: append([]string{"\x00"}, t.Path[1:]...)})
		}
	}
	return sqlwitness.NewCatalogue(all)
}

// where names the text's place in a few words.
func (t text) where() string {
	name := plain(t.name)
	kind := strings.ToLower(plain(t.kind))
	switch {
	case t.dbt():
		return "the dbt model " + name
	case kind == "view" || kind == "materialized view":
		if schema := plain(t.schema); schema != "" && !strings.Contains(name, ".") {
			name = schema + "." + name
		}
		return "the " + kind + " " + name
	case kind == "data model object":
		kind = "query"
	}
	return "the " + plain(t.provider) + " " + kind + " " + name
}

// plain is a name on one line without characters nobody sees.
func plain(name string) string {
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, name)), " ")
	if r := []rune(name); len(r) > maxName {
		return string(r[:maxName-1]) + "…"
	}
	return name
}

// joins are the places each join was seen in, by what it says.
type joins map[string][]spot

// spot is where a join was seen, with what tells that another place has the same author: the assets it is or builds and the statement.
type spot struct {
	joinfinder.Seen
	marks []string
}

func (js joins) add(print uint64, j sqlwitness.Join, t text) {
	a, b := ordered(j)
	key := strings.Join(slices.Concat([]string{a.Table, b.Table, fmt.Sprint(j.Converted)}, a.Columns, b.Columns), "\x00")
	js[key] = append(js[key], spot{joinfinder.Seen{A: a, B: b, Converted: j.Converted, Where: t.where(), Asset: t.id, At: t.at}, append([]string{t.id, fmt.Sprint(print)}, t.makes...)})
}

// ordered are the sides of a join in an order that is the same for every text, as is that of their columns.
func ordered(j sqlwitness.Join) (a, b joinfinder.Side) {
	left, right := j.Left, j.Right
	if cmp.Or(strings.Compare(left.Table, right.Table), slices.Compare(left.Columns, right.Columns)) > 0 {
		left, right = right, left
	}
	pairs := make([][2]string, len(left.Columns))
	for i := range pairs {
		pairs[i] = [2]string{left.Columns[i], right.Columns[i]}
	}
	slices.SortFunc(pairs, func(x, y [2]string) int { return slices.Compare(x[:], y[:]) })
	a.Table, b.Table = left.Table, right.Table
	for _, p := range pairs {
		a.Columns, b.Columns = append(a.Columns, p[0]), append(b.Columns, p[1])
	}
	return a, b
}

// newer sorts the newest first, and those of one time by their asset so that the order never changes by itself.
func newer(a, b joinfinder.Seen) int {
	return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Asset, b.Asset))
}

func (js joins) list() []joinfinder.Seen {
	var out []joinfinder.Seen
	for _, key := range slices.Sorted(maps.Keys(js)) {
		places := js[key]
		slices.SortFunc(places, func(a, b spot) int { return newer(a.Seen, b.Seen) })
		told := 0
		for _, i := range authors(places) {
			if told++; told <= maxPlaces {
				out = append(out, places[i].Seen)
			}
		}
	}
	return out
}

// authors gives the first place of each author. Two that share a mark have one, and so do two that each share one with a third.
func authors(places []spot) []int {
	of := make([]int, len(places))
	root := func(i int) int {
		for of[i] != i {
			i = of[i]
		}
		return i
	}
	marked := map[string]int{}
	for i, p := range places {
		of[i] = i
		for _, m := range p.marks {
			if o, ok := marked[m]; ok {
				a, b := root(i), root(o)
				of[max(a, b)] = min(a, b)
			}
			marked[m] = root(i)
		}
	}
	var out []int
	for i := range places {
		if of[i] == i {
			out = append(out, i)
		}
	}
	return out
}
