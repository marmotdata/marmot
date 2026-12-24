// Package joinwitness finds joins in the SQL the catalogue already holds: dbt models, views and what dashboards run. It asks no source and no model, and stores nothing.
package joinwitness

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
)

const (
	// maxTexts is how many assets with SQL are read for one source, the newest, and maxLength how many bytes one's SQL may have.
	maxTexts  = 20_000
	maxLength = 200_000
	// maxPlaces is how many places are given for one join, the newest.
	maxPlaces = 3
	// maxName is how much of a name is told.
	maxName = 100
)

// Finder reads the catalogue's SQL.
type Finder struct{ db *pgxpool.Pool }

// New returns a Finder over the catalogue in db.
func New(db *pgxpool.Pool) *Finder { return &Finder{db} }

// text is the SQL of one asset and what the catalogue knows of it.
type text struct {
	id, name, kind, provider, schema, sql string
	at                                    time.Time
	// linked are the tables asked for that lineage ties it to, and others the names of all else it reads.
	linked, others []string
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
	ARRAY(SELECT DISTINCT COALESCE(o.name, '') FROM lineage_edges e JOIN assets o ON o.mrn = e.source_mrn
		WHERE e.target_mrn = a.mrn AND COALESCE(e.type, '') <> 'CONTAINS' AND e.source_mrn NOT IN (SELECT mrn FROM tables))
FROM tied
JOIN assets a ON a.mrn = tied.mrn
JOIN LATERAL (
	SELECT max(last_seen_at) AS last_seen_at FROM asset_contributions
	WHERE asset_id = a.id AND writer LIKE 'run:%' AND role IN ('native', 'federated', 'community') AND fields->>'query' = a.query
) c ON c.last_seen_at IS NOT NULL
WHERE NOT a.is_stub AND lower(a.query_language) = 'sql' AND octet_length(a.query) BETWEEN 1 AND $2
	AND NOT (lower(a.providers[1]) = 'dbt' AND a.query ~ '\{[{%#]')
ORDER BY c.last_seen_at DESC, a.id LIMIT $3`

// JoinsSeen lists the pairs of columns put equal in SQL the catalogue already has, for the tables of one source, whose IDs are those of their assets. Each join comes with the newest places it was seen in, one for each definition however often that was copied. An error says nothing of the joins, and an empty list that there are none.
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
	all := sqlwitness.NewCatalogue(tables)
	byID := map[string]sqlwitness.Table{}
	for _, t := range tables {
		byID[t.ID] = t
	}
	found := joins{}
	count := 0
	// One text at a time, as they may be large together
	for rows.Next() {
		count++
		var t text
		if err := rows.Scan(&t.id, &t.name, &t.kind, &t.provider, &t.schema, &t.sql, &t.at, &t.linked, &t.others); err != nil {
			return nil, fmt.Errorf("reading the catalogue's SQL: %w", err)
		}
		catalogue := all
		if t.dbt() {
			if python.MatchString(t.sql) {
				continue
			}
		} else {
			// The tool or the database told which tables these are, so a name can only mean one of them. dbt tells less, but writes names whole
			linked := make([]sqlwitness.Table, len(t.linked))
			for i, id := range t.linked {
				linked[i] = byID[id]
			}
			catalogue = sqlwitness.NewCatalogue(linked)
		}
		for _, said := range catalogue.Read(t.sql, dialect, sqlwitness.Place{}).Said {
			for _, j := range said.Joins {
				if !j.More && !t.doubtful(byID[j.Left.Table]) && !t.doubtful(byID[j.Right.Table]) {
					found.add(said.Print, j, t)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the catalogue's SQL: %w", err)
	}
	if count == maxTexts {
		log.Warn().Int("texts", count).Msg("A source has more SQL in the catalogue than is read for its joins, so the oldest was left out")
	}
	return found.list(), nil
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

// doubtful reports whether the text also reads something of the same name that was not asked for, such as another database's orders, so that either may be meant.
func (t text) doubtful(table sqlwitness.Table) bool {
	name := table.Path[len(table.Path)-1]
	return slices.ContainsFunc(t.others, func(other string) bool {
		return strings.EqualFold(other[strings.LastIndex(other, ".")+1:], name)
	})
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

// joins are what was seen, by what a join says and then by the statement that said it.
type joins map[string]map[uint64]joinfinder.Seen

func (js joins) add(print uint64, j sqlwitness.Join, t text) {
	key := strings.Join(slices.Concat([]string{j.Left.Table, j.Right.Table, fmt.Sprint(j.Converted)}, j.Left.Columns, j.Right.Columns), "\x00")
	if js[key] == nil {
		js[key] = map[uint64]joinfinder.Seen{}
	}
	seen := joinfinder.Seen{
		A: joinfinder.Side(j.Left), B: joinfinder.Side(j.Right),
		Converted: j.Converted, Where: t.where(), Asset: t.id, At: t.at,
	}
	if before, known := js[key][print]; !known || newer(seen, before) < 0 {
		js[key][print] = seen
	}
}

// newer sorts the newest first, and those of one time by their asset so that the order never changes by itself.
func newer(a, b joinfinder.Seen) int {
	return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Asset, b.Asset))
}

func (js joins) list() []joinfinder.Seen {
	var keys []string
	for key := range js {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var out []joinfinder.Seen
	for _, key := range keys {
		var places []joinfinder.Seen
		for _, seen := range js[key] {
			places = append(places, seen)
		}
		slices.SortFunc(places, newer)
		// An asset with several queries is one place
		told := map[string]bool{}
		for _, p := range places {
			if len(told) < maxPlaces && !told[p.Asset] {
				told[p.Asset] = true
				out = append(out, p)
			}
		}
	}
	return out
}
