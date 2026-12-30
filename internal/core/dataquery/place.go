package dataquery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/fault"
)

// place is where a statement can run on a server with several databases, when the source's settings name none. It only says where a statement is planned: who may run it is decided on the plan, as for any other.
type place struct {
	// tries are the databases to plan it in, first to last, with "" for the one the settings lead to. The first that can plan it runs it.
	tries []string
	// closed is set when the one the settings lead to can plan it with a table that the asker may not view. It is planned there all the same, so that the time it takes doesn't tell, and never runs there.
	closed bool
	// refusal is why none was chosen, which is said when the statement can't be planned as it is either.
	refusal error
	// several is set when the source has tables in more than one database, so that it is worth saying which it was.
	several bool
	// there is the one database that was found, and elsewhere says that databases it didn't run in have tables of the same names.
	there, elsewhere string
}

// others is what to say of a statement that ran in a database.
func (p *place) others(database string) string {
	if strings.EqualFold(database, p.there) {
		return ""
	}
	return p.elsewhere
}

// misplaced is the refusal of a statement that no single database was found for. It names nothing that the asker may not view.
type misplaced string

func (m misplaced) Error() string { return ErrQueryFailed.Error() + ": " + string(m) }

func (m misplaced) Unwrap() error { return ErrQueryFailed }

// PlacedTable is a catalogued table by where it is on its server.
type PlacedTable struct {
	AssetID, Database, Schema, Name string
}

// tablesNamed is the paths that stand where a table does in a statement, each part as the source stores it. It says nothing of what it can't read.
func tablesNamed(dialect, statement string) (out [][]string) {
	defer fault.Caught(nil, "Could not read a statement for the database its tables are in", func() { out = nil })
	ways := readings(statement, dialect)
	if len(ways)*max(len(statement), leastRead) > maxRead {
		return nil
	}
	for _, r := range ways {
		toks, ends, _ := r.tokens(statement)
		n := &nameScan{dialect: dialect, toks: toks, tables: map[string][]sqlToken{}}
		if !ends {
			continue
		}
		if n.read(); n.wrong {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(n.tables)) {
			var path []string
			for _, t := range n.tables[key] {
				path = append(path, n.fold(t))
			}
			out = append(out, path)
		}
		return out
	}
	return nil
}

// databasesKept is how long the databases that a source has tables in are remembered. They only decide whether a result says which one it is from, and reading them goes through all the source's tables.
const databasesKept = time.Minute

type keptDatabases struct {
	names []string
	at    time.Time
}

func (s *service) databasesOf(ctx context.Context, source *Source, label string) ([]string, error) {
	if kept, ok := s.databases.Load(source.ID); ok {
		if kept, ok := kept.(keptDatabases); ok && time.Since(kept.at) < databasesKept {
			return kept.names, nil
		}
	}
	names, err := s.repo.SourceDatabases(ctx, source.ID, label)
	if err == nil {
		s.databases.Store(source.ID, keptDatabases{names, time.Now()})
	}
	return names, err
}

// placeOf finds the database that holds the tables a statement names, by what the source's own pipeline said of those the principal may view.
func (s *service) placeOf(ctx context.Context, principal auth.Principal, source *Source, statement string) (*place, error) {
	out := &place{tries: []string{""}}
	locator := sourceTableLocators[source.PluginID]
	if source.Served || len(source.Config) == 0 || !locator.eachDatabase(source.Config) {
		return out, nil
	}
	names := tablesNamed(dialectOf(source.PluginID), statement)
	if len(names) == 0 {
		return out, nil
	}
	found, err := s.databasesOf(ctx, source, locator.label)
	if err != nil {
		return nil, err
	}
	out.several = len(reachable(source.Config, found)) > 1
	last := make([]string, len(names))
	for i, name := range names {
		last[i] = name[len(name)-1]
	}
	all, err := s.repo.TablesNamed(ctx, source.Writer, last)
	if err != nil {
		return nil, err
	}
	everything, err := s.opts.Sight.SeesEverything(ctx, principal)
	if err != nil {
		return nil, fmt.Errorf("reading what may be viewed: %w", err)
	}
	ids := make([]string, len(all))
	for i, t := range all {
		ids[i] = t.AssetID
	}
	seen, err := s.opts.Sight.Sees(ctx, principal, ids)
	if err != nil {
		return nil, fmt.Errorf("reading what may be viewed: %w", err)
	}
	var tables, hidden []PlacedTable
	for _, t := range all {
		switch {
		case len(reachable(source.Config, []string{t.Database})) == 0:
		case seen[t.AssetID]:
			tables = append(tables, t)
		default:
			hidden = append(hidden, t)
		}
	}

	usual := locator.database.fallback
	look := lookup{crosses: locator.database.crosses}
	for _, in := range locator.bare(source.Config) {
		look.path = append(look.path, in["schema"])
	}
	var (
		known  []namedIn
		common []string
		// whole is set while each name says its database too
		whole = true
	)
	for _, name := range names {
		in, _ := look.find(name, tables)
		if len(name) == 3 && len(in) == 0 && everything && len(reachable(source.Config, name[:1])) > 0 {
			// The catalog may know the database and not yet the table
			there, err := s.repo.HasTablesIn(ctx, source.Writer, name[0])
			if err != nil {
				return nil, err
			}
			if there {
				in = []string{name[0]}
			}
		}
		whole = whole && (len(name) == 3 || look.crosses && len(name) == 2 && slices.Equal(in, name[:1]))
		if len(in) == 0 {
			continue
		}
		if len(known) == 0 {
			common = in
		} else {
			common = slices.DeleteFunc(slices.Clone(common), func(d string) bool { return !slices.Contains(in, d) })
		}
		known = append(known, namedIn{name, in})
	}
	if len(known) == 0 {
		return out, nil
	}
	if slices.Contains(common, usual) {
		if rest := slices.DeleteFunc(slices.Clone(common), func(d string) bool { return d == usual }); len(rest) > 0 {
			out.elsewhere = alsoIn(known, rest, look, tables)
		}
		return out, nil
	}
	// What the asker may not view in the usual database is not to be found out by a statement that was meant for another
	out.closed = slices.ContainsFunc(names, func(name []string) bool {
		in, others := look.find(name, hidden)
		return slices.Contains(in, usual) || slices.Contains(others, usual)
	})
	if len(common) == 1 {
		// A name alone goes on meaning the table it meant before the catalog knew of the others, which it may not have in the usual database
		out.there, out.elsewhere = common[0], alsoIn(known, common, look, tables)
		if out.tries = []string{"", out.there}; whole {
			out.tries = []string{out.there, ""}
		}
		return out, nil
	}
	if len(common) > 1 {
		out.refusal = misplaced(fmt.Sprintf("%s in several databases: %s. Write the database of the one you mean too, as in %s.", namesAre(known), listed(common), look.example(known, common[0], tables)))
		return out, nil
	}
	parts := make([]string, len(known))
	for i, k := range known {
		parts[i] = strings.Join(k.name, ".") + " is in " + listed(k.in)
	}
	if look.crosses {
		out.refusal = misplaced(fmt.Sprintf("these tables are in different databases: %s. Write the database of each too, as in %s.", strings.Join(parts, "; "), look.example(known, known[0].in[0], tables)))
	} else {
		out.refusal = misplaced(fmt.Sprintf("a statement reads one database, and these tables are in different ones: %s. Query each database on its own.", strings.Join(parts, "; ")))
	}
	return out, nil
}

func alsoIn(known []namedIn, databases []string, look lookup, tables []PlacedTable) string {
	return fmt.Sprintf("%s also in %s. To read one there, write its database too, as in %s.", namesAre(known), listed(databases), look.example(known, databases[0], tables))
}

// namedIn is a table as a statement names it, with the databases that have one of that name.
type namedIn struct {
	name []string
	in   []string
}

// lookup finds tables as an engine does.
type lookup struct {
	// path is the schemas it looks in for a name alone.
	path []string
	// crosses is set where database.table is a table in the public schema of that database.
	crosses bool
}

// find gives the databases that have a table of a name. others are those that have it where a name alone doesn't lead, unless the login's settings say otherwise.
func (l lookup) find(name []string, tables []PlacedTable) (in, others []string) {
	where := func(matches func(PlacedTable) bool) (out []string) {
		for _, t := range tables {
			if t.Name == name[len(name)-1] && matches(t) {
				out = append(out, t.Database)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	switch len(name) {
	case 1:
		in = where(func(t PlacedTable) bool { return slices.Contains(l.path, t.Schema) })
		others = where(func(t PlacedTable) bool { return !slices.Contains(l.path, t.Schema) })
		if len(in) == 0 {
			in, others = others, nil
		}
	case 2:
		in = where(func(t PlacedTable) bool { return t.Schema == name[0] })
		if len(in) == 0 && l.crosses {
			in = where(func(t PlacedTable) bool { return t.Database == name[0] && t.Schema == "public" })
		}
	case 3:
		in = where(func(t PlacedTable) bool { return t.Database == name[0] && t.Schema == name[1] })
	}
	return in, others
}

// example is how a statement names one of the tables in a database.
func (l lookup) example(known []namedIn, database string, tables []PlacedTable) string {
	for _, k := range known {
		if len(k.name) == 3 {
			continue
		}
		for _, t := range tables {
			if t.Database != database {
				continue
			}
			if in, _ := l.find(k.name, []PlacedTable{t}); len(in) == 0 {
				continue
			}
			if len(k.name) == 1 && !slices.Contains(l.path, t.Schema) && slices.ContainsFunc(tables, func(o PlacedTable) bool {
				return o.Database == database && o.Name == t.Name && slices.Contains(l.path, o.Schema)
			}) {
				continue
			}
			return quoteIdent(t.Database) + "." + quoteIdent(t.Schema) + "." + quoteIdent(t.Name)
		}
	}
	return "database.schema.table"
}

func namesAre(known []namedIn) string {
	names := make([]string, len(known))
	for i, k := range known {
		names[i] = strings.Join(k.name, ".")
	}
	if len(names) == 1 {
		return names[0] + " is"
	}
	return listed(names) + " are"
}

// listed is names in a sentence.
func listed(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// planIn plans a statement in the first of its databases that can and leaves the runner there. database is empty when that is the one the settings lead to.
func (s *service) planIn(ctx context.Context, runner sourceRunner, at *place, plan func() ([]string, error)) (resources []string, database string, err error) {
	for _, database := range at.tries {
		if local, ok := runner.(localRunner); ok && len(at.tries) > 1 {
			delete(local.config, "query_database")
		}
		in(database, runner)
		resources, failed := plan()
		if failed == nil && (database != "" || !at.closed) {
			return resources, database, nil
		}
		if failed == nil {
			continue
		}
		// What the database that was found has to say tells more than that the usual one has no such table
		if err == nil || database != "" {
			err = failed
		}
		if ctx.Err() != nil || SignInRefused(failed) || failureReason(failed) != ReasonSourceError {
			return nil, "", failed
		}
	}
	if at.refusal != nil {
		return nil, "", at.refusal
	}
	return nil, "", err
}

// databaseOf is the database that all the planned tables are in, or empty.
func databaseOf(resources []string) string {
	database := ""
	for _, id := range resources {
		if isSourceMRN(id) {
			continue
		}
		m, err := mrn.ParseMRN(id)
		if err != nil {
			return ""
		}
		path := pathOf(m)
		if len(path) != 3 || database != "" && path[0] != database {
			return ""
		}
		database = path[0]
	}
	return database
}

// asMisplaced is the plain words of a refusal, for the query log.
func asMisplaced(err error) (error, bool) {
	var m misplaced
	if errors.As(err, &m) {
		return errors.New(string(m)), true
	}
	return nil, false
}

// ofPipeline is the tables and views that a pipeline's runs sent and still send, each where its own run said it is. What people, other pipelines or the API say of an asset places nothing.
const ofPipeline = `
	FROM asset_contributions c
	JOIN assets a ON a.id = c.asset_id
	CROSS JOIN LATERAL (
		SELECT COALESCE(c.fields->'metadata'->>'database', '') AS database, COALESCE(c.fields->'metadata'->>'schema', '') AS schema,
		       COALESCE(c.fields->'metadata'->>'table_name', c.fields->>'name', '') AS name
	) at
	WHERE c.writer = $1 AND a.type IN ('Table', 'View', 'Materialized View')
	  AND at.database <> '' AND at.schema <> '' AND at.schema <> ALL($2)`

// TablesNamed gives the tables and views of some names that a pipeline sends, by where they are. An MRN ends in the name, which finds them without reading them all.
func (r *PostgresRepository) TablesNamed(ctx context.Context, writer string, names []string) ([]PlacedTable, error) {
	ends := make([]string, len(names))
	for i, name := range names {
		ends[i] = "%" + likeEscaper.Replace(strings.TrimPrefix(mrn.JoinPath("x", name), "x"))
	}
	rows, err := r.db.Query(ctx, `SELECT a.id, at.database, at.schema, at.name`+ofPipeline+` AND at.name = ANY($3) AND a.mrn LIKE ANY($4) ORDER BY at.database, at.schema, at.name`, writer, systemSchemas, names, ends)
	if err != nil {
		return nil, fmt.Errorf("finding tables by name: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PlacedTable])
}

// HasTablesIn reports whether a pipeline sends tables of a database.
func (r *PostgresRepository) HasTablesIn(ctx context.Context, writer, database string) (there bool, err error) {
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1`+ofPipeline+` AND at.database = $3)`, writer, systemSchemas, database).Scan(&there); err != nil {
		return false, fmt.Errorf("looking for a database's tables: %w", err)
	}
	return there, nil
}
