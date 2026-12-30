package dataquery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
)

// SourceTable is a catalogued table that a queryable source can read, with a
// statement that previews it in the source's own dialect.
type SourceTable struct {
	MRN             string   `json:"mrn"`
	AssetID         string   `json:"asset_id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Schema          string   `json:"schema,omitempty"`
	Description     string   `json:"description,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Queries         int64    `json:"queries"`
	SampleStatement string   `json:"sample_statement,omitempty"`
	// RowCount is the table's size as its plugin last reported it in the catalog, when it reports one.
	RowCount *int64 `json:"row_count,omitempty"`
	// place is its schema and its name there.
	place [2]string
	// Database is the one it is in, where the source has tables in several and a query reaches one.
	Database string `json:"database,omitempty"`
	// Bare is set for the table a query reads when it gives this name without a schema or database, where the source's settings tell. Of several tables with one name, at most one has it.
	Bare bool `json:"bare,omitempty"`
	// Alike is set when nothing matches the search and this table's name is only spelt like it.
	Alike bool `json:"alike,omitempty"`
	// In is the schema that a query may leave out or write whatever the catalog has, such as main in SQLite.
	In string `json:"in,omitempty"`
	// Replaced is the table that somebody said replaces this one, which the list has before it when both are on it.
	Replaced *asset.Replaced `json:"replaced,omitempty"`
} // @name QuerySourceTable

// SourceTablesFilter narrows the tables listed for a source. Metadata pins
// asset metadata keys to values, so a source only lists tables it can reach.
type SourceTablesFilter struct {
	SourceID string
	// AssetID, when set, narrows the list to that one asset.
	AssetID string
	// SourceLabel names the plugin's entry in an asset's sources, whose
	// properties win over the merged metadata when several plugins describe
	// the same table.
	SourceLabel string
	Search      string
	Metadata    map[string]string
	Required    []string
	Limit       int
	// First is what the metadata of the tables read by a name alone has, the first that holds one of the name before the next. With a Search they go before others of the same name.
	First []map[string]string
	// Alike lists the tables with a name spelt like Search, closest first, in place of those that contain it.
	Alike bool
	// ByWorth lists tables alone and no partitions, and after those that were queried the ones most depends on.
	ByWorth bool
	// EveryDatabase lists the tables of all databases of a source whose settings name none, and not only of the one its queries run in.
	EveryDatabase bool
	// Queried lists the tables that people's queries reach, with the database in each statement where the source has several.
	Queried bool
	// Databases, when set, are the only ones to list tables of.
	Databases []string
	// Assets, when set, narrows the list to the tables a restricted principal may query (see Visibility).
	Assets func(idExpr string, next int) (sql string, args []any)
}

// sourceTableLocator says which tables a plugin's queries can reach and how
// to write a preview statement for one.
type sourceTableLocator struct {
	label     string
	required  []string
	metadata  func(config map[string]any) map[string]string
	statement func(meta map[string]any, name string) string
	// bare, when set, is where the engine looks for a table named without a schema or database, first to last, as metadata. It is nil where the config cannot tell.
	bare func(config map[string]any) []map[string]string
	// in is the engine's default schema, where a query may write or leave it out otherwise than the plugin catalogues it.
	in string
	// database, when set, is how the plugin picks the database its queries run in from the databases the source has tables in, for a config that names none. It replaces metadata's pin.
	database *databaseChoice
}

// databaseChoice mirrors how a plugin that catalogues every database on a server picks the one its queries run in: the fallback while it holds tables, else the database it was told to connect to, else the only database with tables, else the fallback.
type databaseChoice struct {
	fallback string
	// scoped is set when the config's database limits discovery to that database, so queries run in it whatever else the server holds.
	scoped bool
	// connects is set when the config's database is only the one the plugin connects to first.
	connects bool
	// each is set when a query runs in the database its tables are in, for a config that names none.
	each bool
	// crosses is set when a statement can name a table as database.table, in the public schema of a database.
	crosses bool
}

// eachDatabase reports whether a source's queries run in whichever database their tables are in.
func (l sourceTableLocator) eachDatabase(config map[string]any) bool {
	return l.database != nil && l.database.each && l.database.named(config) == ""
}

// named is the database the config itself settles on, or "".
func (c databaseChoice) named(config map[string]any) string {
	if database := settingText(config, "query_database"); database != "" {
		return database
	}
	if c.scoped {
		return settingText(config, "database")
	}
	return ""
}

// settingText is what a plugin reads for a setting that is a text. It takes the name in any case, the last of several, and a number for a text, so a database called 2024 counts without quotes.
func settingText(config map[string]any, name string) string {
	keys := plugin.SettingKeys(config, name)
	if len(keys) == 0 || config[keys[len(keys)-1]] == nil {
		return ""
	}
	return fmt.Sprint(config[keys[len(keys)-1]])
}

// choose returns the database queries run in, given the databases the source has tables in.
func (c databaseChoice) choose(config map[string]any, found []string) string {
	if database := c.named(config); database != "" {
		return database
	}
	if slices.Contains(found, c.fallback) {
		return c.fallback
	}
	if database := configString(config, "database"); c.connects && database != "" && database != c.fallback {
		return database
	}
	if len(found) == 1 {
		return found[0]
	}
	return c.fallback
}

// QueryDatabaseWarning says which database a source's queries would run in when its tables are in several and its config does not say which to query, or "" when there is nothing to choose, as where a query runs in the database its tables are in. databases are the ones a connection test found tables in.
func QueryDatabaseWarning(pluginID string, config map[string]any, databases []string) string {
	locator, ok := sourceTableLocators[pluginID]
	if !ok || locator.database == nil || locator.database.each || locator.database.named(config) != "" {
		return ""
	}
	found := userDatabases(databases)
	if len(found) < 2 {
		return ""
	}
	return fmt.Sprintf("Tables were found in several databases: %s. Queries run in %s unless you set Query Database.",
		strings.Join(found, ", "), locator.database.choose(config, found))
}

// userDatabases sorts databases, once each, without the ones a cloud provider keeps for itself, which plugins never pick.
func userDatabases(databases []string) []string {
	var out []string
	for _, database := range databases {
		if database != "" && !slices.Contains(managedDatabases, database) {
			out = append(out, database)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// reachable is userDatabases without those that a config leaves out, whatever the catalog still holds of them, and without names that begin with a slash, which a connection string drops and so leads to another database.
func reachable(config map[string]any, databases []string) []string {
	var left []string
	for _, key := range plugin.SettingKeys(config, "exclude_databases") {
		names, _ := config[key].([]any)
		for _, database := range names {
			left = append(left, fmt.Sprint(database))
		}
	}
	return slices.DeleteFunc(userDatabases(databases), func(database string) bool {
		return slices.Contains(left, database) || strings.HasPrefix(database, "/")
	})
}

var managedDatabases = []string{"azure_maintenance", "azure_sys", "cloudsqladmin", "rdsadmin"}

var sourceTableLocators = map[string]sourceTableLocator{
	"postgresql": {
		label:     "PostgreSQL",
		required:  []string{"schema"},
		metadata:  queryDatabase("postgres", false),
		database:  &databaseChoice{fallback: "postgres", each: true},
		statement: postgresPreview,
		bare:      postgresPath,
	},
	// TimescaleDB discovers under the PostgreSQL label, but falls back to the
	// discovered database rather than "postgres" when no query database is set.
	"timescale": {
		label:     "PostgreSQL",
		required:  []string{"schema"},
		metadata:  queryDatabase("postgres", true),
		database:  &databaseChoice{fallback: "postgres", scoped: true, each: true},
		statement: postgresPreview,
		bare:      postgresPath,
	},
	// CockroachDB names assets db.schema.table, so the statement is built
	// from the metadata, never the name.
	"cockroachdb": {
		label:     "CockroachDB",
		required:  []string{"schema", "table_name"},
		metadata:  queryDatabase("defaultdb", true),
		database:  &databaseChoice{fallback: "defaultdb", scoped: true, each: true, crosses: true},
		statement: postgresPreview,
		bare:      postgresPath,
	},
	// Redshift queries run through the Data API on one database: query_database, else the database the plugin connects to, else dev.
	"redshift": {
		label:     "Redshift",
		required:  []string{"database", "schema", "table_name"},
		metadata:  queryDatabase("dev", true),
		statement: postgresPreview,
		bare:      postgresPath,
	},
	// RisingWave names assets db.schema.object like CockroachDB and queries one database: query_database, else dev while it holds anything, else the database the plugin connects to.
	"risingwave": {
		label:     "RisingWave",
		required:  []string{"schema", "table_name"},
		metadata:  queryDatabase("dev", false),
		database:  &databaseChoice{fallback: "dev", connects: true},
		statement: postgresPreview,
		bare:      postgresPath,
	},
	"trino": {
		label:    "Trino",
		required: []string{"catalog", "schema", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			return previewStatement(quoteIdent(metaString(meta, "catalog")) + "." +
				quoteIdent(metaString(meta, "schema")) + "." + quoteIdent(metaString(meta, "table_name")))
		},
	},
	// MySQL and MariaDB connect to one database, and queries reach that
	// database alone. Double quotes are string literals there, so names take
	// backticks.
	"mysql": {
		label:    "MySQL",
		required: []string{"database", "table_name"},
		metadata: func(config map[string]any) map[string]string {
			return map[string]string{"database": configString(config, "database")}
		},
		statement: mysqlPreview,
	},
	"mariadb": {
		label:    "MariaDB",
		required: []string{"database", "table_name"},
		metadata: func(config map[string]any) map[string]string {
			database := configString(config, "query_database")
			if database == "" {
				database = configString(config, "database")
			}
			return map[string]string{"database": database}
		},
		statement: mysqlPreview,
	},
	// ClickHouse reads across databases, so names are always database-qualified.
	"clickhouse": {
		label: "ClickHouse",
		bare: func(config map[string]any) []map[string]string {
			return []map[string]string{{"database": cmp.Or(configString(config, "database"), "default")}}
		},
		required: []string{"database", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			return previewStatement(quoteIdent(metaString(meta, "database")) + "." + quoteIdent(metaString(meta, "table_name")))
		},
	},
	// Oracle folds unquoted names to upper case and stores them that way, so
	// names are always quoted exactly as catalogued, and it has no LIMIT.
	"oracle": {
		label: "Oracle",
		bare: func(config map[string]any) []map[string]string {
			return []map[string]string{{"schema": configString(config, "user")}}
		},
		required: []string{"schema", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			return "SELECT *\nFROM " + alwaysQuoteIdent(metaString(meta, "schema")) + "." +
				alwaysQuoteIdent(metaString(meta, "table_name")) + "\nFETCH FIRST 10 ROWS ONLY"
		},
	},
	// SQL Server queries reach every database the login can open, so names are database.schema.table, each in brackets, and it has no LIMIT.
	"mssql": {
		label: "SQL Server",
		bare: func(config map[string]any) []map[string]string {
			return []map[string]string{{"database": cmp.Or(configString(config, "query_database"), configString(config, "database"), "master"), "schema": "dbo"}}
		},
		required: []string{"database", "schema", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			return "SELECT TOP 10 *\nFROM " + bracketIdent(metaString(meta, "database")) + "." +
				bracketIdent(metaString(meta, "schema")) + "." + bracketIdent(metaString(meta, "table_name"))
		},
	},
	// A SQLite or DuckDB source is a single file, so its schedule link is all
	// the scoping it needs.
	"sqlite": {
		label:    "SQLite",
		in:       "main",
		required: []string{"table_name"},
		statement: func(meta map[string]any, _ string) string {
			return previewStatement(quoteIdent(metaString(meta, "table_name")))
		},
	},
	"duckdb": {
		label:    "DuckDB",
		in:       "main",
		bare:     bareIn("schema", "main"),
		required: []string{"schema", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			schema, table := metaString(meta, "schema"), metaString(meta, "table_name")
			if schema == "main" {
				return previewStatement(quoteIdent(table))
			}
			return previewStatement(quoteIdent(schema) + "." + quoteIdent(table))
		},
	},
	// BigQuery sets no default dataset on a query, so names are fully
	// qualified, and project ids with hyphens must be quoted.
	"bigquery": {
		label:    "BigQuery",
		required: []string{"project_id", "dataset_id", "table_id"},
		metadata: func(config map[string]any) map[string]string {
			return map[string]string{"project_id": configString(config, "project_id")}
		},
		statement: func(meta map[string]any, _ string) string {
			return previewStatement("`" + bigqueryIdent(metaString(meta, "project_id")) + "." +
				bigqueryIdent(metaString(meta, "dataset_id")) + "." + bigqueryIdent(metaString(meta, "table_id")) + "`")
		},
	},
	// Databricks reads every catalog the warehouse's principal may, so names are catalog.schema.table, each part in backticks.
	"databricks": {
		label:    "Databricks",
		required: []string{"catalog", "schema", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			return previewStatement(backtickIdent(metaString(meta, "catalog")) + "." +
				backtickIdent(metaString(meta, "schema")) + "." + backtickIdent(metaString(meta, "table_name")))
		},
	},
	// Neo4j queries are Cypher, and a label is read by matching its nodes. USE names the database, as a session's own database is the user's home database unless the pipeline sets query_database.
	"neo4j": {
		label:    "Neo4j",
		required: []string{"database", "label"},
		statement: func(meta map[string]any, _ string) string {
			return "USE " + backtickIdent(metaString(meta, "database")) + "\nMATCH (n:" + backtickIdent(metaString(meta, "label")) + ")\nRETURN n\nLIMIT 10"
		},
	},
	// Salesforce queries are SOQL, which has no SELECT * but takes FIELDS(STANDARD) with a LIMIT, and names an object by its API name alone, since an org has no schemas.
	"salesforce": {
		label:    "Salesforce",
		required: []string{"object_name"},
		statement: func(meta map[string]any, _ string) string {
			return "SELECT FIELDS(STANDARD)\nFROM " + metaString(meta, "object_name") + "\nLIMIT 10"
		},
	},
	// Snowflake queries reach every database the role can read, so names are fully qualified and always quoted, as Snowflake folds unquoted names to upper case.
	"snowflake": {
		label:    "Snowflake",
		required: []string{"database", "schema", "table_name"},
		statement: func(meta map[string]any, _ string) string {
			return previewStatement(alwaysQuoteIdent(metaString(meta, "database")) + "." +
				alwaysQuoteIdent(metaString(meta, "schema")) + "." + alwaysQuoteIdent(metaString(meta, "table_name")))
		},
	},
	// Dremio paths have any number of levels, so the plugin stores each dataset's path as a quoted SQL reference; one that is not a run of quoted names gets no statement.
	"dremio": {
		label:    "Dremio",
		required: []string{"qualified_name"},
		statement: func(meta map[string]any, _ string) string {
			name := metaString(meta, "qualified_name")
			if !dremioQualifiedName.MatchString(name) {
				return ""
			}
			return previewStatement(name)
		},
	},
	// Spanner queries run against one database, query_instance and query_database, else the only configured instance and database, so only that database's tables are listed. GoogleSQL quotes names in backticks and the PostgreSQL dialect in double quotes.
	"spanner": {
		label:    "Spanner",
		bare:     bareIn("schema", ""),
		required: []string{"instance_id", "database_id", "table_name"},
		metadata: func(config map[string]any) map[string]string {
			return map[string]string{
				"instance_id": configOrOnly(config, "query_instance", "instances"),
				"database_id": configOrOnly(config, "query_database", "databases"),
			}
		},
		statement: func(meta map[string]any, _ string) string {
			quote := func(id string) string { return "`" + bigqueryIdent(id) + "`" }
			if metaString(meta, "dialect") == "POSTGRESQL" {
				quote = alwaysQuoteIdent
			}
			table := quote(metaString(meta, "table_name"))
			if schema := metaString(meta, "schema"); schema != "" {
				table = quote(schema) + "." + table
			}
			return previewStatement(table)
		},
	},
}

// dremioQualifiedName is a Dremio dataset path written as double-quoted names joined by dots, with "" inside a name.
var dremioQualifiedName = regexp.MustCompile(`^"(?:[^"]|"")+"(?:\."(?:[^"]|"")+")+$`)

// queryDatabase pins a Postgres-wire source's tables to the database its
// queries connect to: query_database, else the discovered database when the
// plugin falls back to it, else the plugin's default.
func queryDatabase(fallback string, discovered bool) func(map[string]any) map[string]string {
	return func(config map[string]any) map[string]string {
		database := settingText(config, "query_database")
		if database == "" && discovered {
			database = settingText(config, "database")
		}
		if database == "" {
			database = fallback
		}
		return map[string]string{"database": database}
	}
}

func postgresPreview(meta map[string]any, name string) string {
	schema := metaString(meta, "schema")
	table := metaString(meta, "table_name")
	if table == "" {
		table = name
	}
	if schema == "" || schema == "public" {
		return previewStatement(quoteIdent(table))
	}
	return previewStatement(quoteIdent(schema) + "." + quoteIdent(table))
}

// bareIn looks in one schema or database, whose metadata key is key.
func bareIn(key, name string) func(map[string]any) []map[string]string {
	return func(map[string]any) []map[string]string { return []map[string]string{{key: name}} }
}

// postgresPath is PostgreSQL's own search path, "$user", public. A role or database with another one is not known here, which is why a note that goes by it names the other tables too.
func postgresPath(config map[string]any) []map[string]string {
	var out []map[string]string
	if user := cmp.Or(configString(config, "db_user"), configString(config, "user")); user != "" {
		out = append(out, map[string]string{"schema": user})
	}
	return append(out, map[string]string{"schema": "public"})
}

// markBare sets Bare on the one table of each name that is found first in places.
func markBare(tables []SourceTable, meta map[string]map[string]any, places []map[string]string) {
	marked := map[string]bool{}
	for _, place := range places {
		for i := range tables {
			m := meta[tables[i].MRN]
			name := strings.ToLower(cmp.Or(metaString(m, "table_name"), tables[i].Name))
			in := !marked[name]
			for key, value := range place {
				in = in && strings.EqualFold(metaString(m, key), value)
			}
			if in {
				tables[i].Bare, marked[name] = true, true
			}
		}
	}
}

func mysqlPreview(meta map[string]any, _ string) string {
	return previewStatement(backtickIdent(metaString(meta, "database")) + "." + backtickIdent(metaString(meta, "table_name")))
}

// systemSchemas are left out of source table lists: nobody wants to preview
// the engine's own catalog.
var systemSchemas = []string{
	"pg_catalog", "information_schema", "pg_toast",
	"crdb_internal", "pg_extension",
	"timescaledb_information", "timescaledb_experimental",
	"_timescaledb_catalog", "_timescaledb_internal", "_timescaledb_config", "_timescaledb_cache", "_timescaledb_functions",
}

func previewStatement(table string) string {
	return "SELECT *\nFROM " + table + "\nLIMIT 10"
}

// likeEscaper makes user input literal inside an ILIKE pattern.
var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

var plainIdent = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// reservedIdents are words that tables are named by and that mean something else where a table is expected, in PostgreSQL, Trino, ClickHouse, SQLite or DuckDB. A bare user even reads as the person signed in.
var reservedIdents = strings.Fields("all analyze and any array as asc authorization between binary both by case cast check collate collation column constraint create cross current_date current_user cube default delete desc distinct do else end escape except exists false fetch for foreign freeze from full grant group grouping having in index initially inner insert intersect into is join lateral leading left like limit localtime natural not null offset on only or order outer overlaps placing primary references returning right rollup select session_user set similar some symmetric table tablesample then to trailing transaction trigger true union unique unnest update user using values variadic verbose when where window with")

// quoteIdent leaves plain lower-case identifiers bare and double-quotes
// anything else, which is valid in both PostgreSQL and Trino.
func quoteIdent(id string) string {
	if plainIdent.MatchString(id) && !slices.Contains(reservedIdents, id) {
		return id
	}
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

// alwaysQuoteIdent double-quotes a name whatever it looks like, for engines that fold unquoted names.
func alwaysQuoteIdent(id string) string {
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

// backtickIdent quotes a MySQL or MariaDB name, doubling any backtick in it.
func backtickIdent(id string) string {
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}

// bracketIdent quotes a SQL Server name, doubling any closing bracket in it.
func bracketIdent(id string) string {
	return "[" + strings.ReplaceAll(id, "]", "]]") + "]"
}

// bigqueryIdent escapes one part of a backtick-quoted BigQuery path.
func bigqueryIdent(id string) string {
	return strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(id)
}

// configOrOnly returns the string setting key, else the single entry of the list setting list, else "".
func configOrOnly(config map[string]any, key, list string) string {
	if v := configString(config, key); v != "" {
		return v
	}
	switch items := config[list].(type) {
	case []any:
		if len(items) == 1 {
			v, _ := items[0].(string)
			return v
		}
	case []string:
		if len(items) == 1 {
			return items[0]
		}
	}
	return ""
}

func configString(config map[string]any, key string) string {
	v, _ := config[key].(string)
	return v
}

func metaString(meta map[string]any, key string) string {
	v, _ := meta[key].(string)
	return v
}

func (r *PostgresRepository) ListSourceTables(ctx context.Context, f SourceTablesFilter) ([]SourceTable, map[string]map[string]any, error) {
	args := []any{f.SourceID, "%" + likeEscaper.Replace(f.Search) + "%", systemSchemas, time.Now().Add(-30 * 24 * time.Hour), f.SourceLabel}
	prop := func(keyArg int) string {
		return fmt.Sprintf("COALESCE(props->>$%d, a.metadata->>$%d)", keyArg, keyArg)
	}
	where := ""
	for key, value := range f.Metadata {
		args = append(args, key, value)
		where += fmt.Sprintf(" AND %s = $%d", prop(len(args)-1), len(args))
	}
	if f.AssetID != "" {
		args = append(args, f.AssetID)
		where += fmt.Sprintf(" AND a.id = $%d", len(args))
	}
	if f.Databases != nil {
		args = append(args, "database", f.Databases)
		where += fmt.Sprintf(" AND %s = ANY($%d)", prop(len(args)-1), len(args))
	}
	for _, key := range f.Required {
		args = append(args, key)
		where += fmt.Sprintf(" AND COALESCE(%s, '') <> ''", prop(len(args)))
	}
	if f.Assets != nil {
		cond, condArgs := f.Assets("a.id", len(args)+1)
		args = append(args, condArgs...)
		where += " AND " + cond
	}
	order := "COALESCE(u.queries, 0) DESC, a.name, a.mrn"
	// The log is read once for all tables, as before PostgreSQL 18 no index finds one by its MRN alone. Settings that pin the tables make thousands look like one row to the planner, which then goes through the log or the counts again for each: hence the array, planned as ten rows, and the counts in one object
	counted := "counted AS (SELECT mrn AS of, mrn FROM listed UNION SELECT mrn, mrn FROM unnest(ARRAY(SELECT mrn FROM listed)) mrn)"
	match := "a.name ILIKE $2"
	switch {
	case f.Search == "" || f.ByWorth:
	case f.Alike:
		args = append(args, f.Search)
		match = fmt.Sprintf("$2::text IS NOT NULL AND word_similarity($%d, a.name) >= 0.3", len(args))
		order = fmt.Sprintf("word_similarity($%[1]d, a.name) DESC, similarity($%[1]d, a.name) DESC, ", len(args)) + order
	default:
		// The one of that very name goes first, and of several the one a query reads by it, so that a limit never cuts them
		args = append(args, f.Search)
		first := fmt.Sprintf("(lower(COALESCE(props->>'table_name', a.metadata->>'table_name', a.name)) = lower($%d)) DESC, ", len(args))
		for _, place := range f.First {
			in := "true"
			for _, key := range slices.Sorted(maps.Keys(place)) {
				args = append(args, key, place[key])
				in += fmt.Sprintf(" AND lower(COALESCE(%s, '')) = lower($%d)", prop(len(args)-1), len(args))
			}
			first += "(" + in + ") DESC, "
		}
		order = first + order
	}
	args = append(args, f.Limit)
	if f.ByWorth {
		// A partition is left out, since its rows are those of the table people mean
		where += ` AND a.type = 'Table' AND NOT EXISTS (
			SELECT 1 FROM lineage_edges e JOIN assets p ON p.mrn = e.source_mrn
			WHERE e.target_mrn = a.mrn AND e.type = 'CONTAINS' AND p.metadata ? 'partition_key')`
		// A query of a partitioned table is logged as one of each of its partitions
		counted = `part AS (
			SELECT a.mrn AS of, e.target_mrn AS mrn FROM listed a JOIN lineage_edges e ON e.source_mrn = a.mrn AND e.type = 'CONTAINS'
			WHERE a.metadata ? 'partition_key'
			UNION
			SELECT part.of, e.target_mrn FROM part JOIN lineage_edges e ON e.source_mrn = part.mrn AND e.type = 'CONTAINS'
		), counted AS (
			SELECT mrn AS of, mrn FROM listed UNION SELECT of, mrn FROM part
		)`
		size := make([]string, len(rowCountKeys))
		for i, key := range rowCountKeys {
			size[i] = "CASE WHEN a.metadata->>'" + key + "' ~ '^[0-9]{1,18}$' THEN (a.metadata->>'" + key + "')::bigint END"
		}
		order = `COALESCE(u.queries, 0) DESC,
			(SELECT count(*) FROM lineage_edges e WHERE e.target_mrn = a.mrn AND e.type = 'FOREIGN_KEY') DESC,
			(SELECT count(DISTINCT e.target_mrn) FROM lineage_edges e WHERE e.source_mrn = a.mrn AND COALESCE(e.type, '') NOT IN ('FOREIGN_KEY', 'CONTAINS')) DESC,
			COALESCE(` + strings.Join(size, ", ") + `, 0) DESC, a.name, a.mrn`
	}

	rows, err := r.db.Query(ctx, `
		WITH RECURSIVE listed AS MATERIALIZED (
			SELECT a.id, a.mrn, a.name, a.type, a.metadata, a.user_description, a.description, a.tags, p.props
			FROM asset_schedules link
			JOIN assets a ON a.id = link.asset_id
			LEFT JOIN LATERAL (
				SELECT s->'properties' AS props
				FROM jsonb_array_elements(COALESCE(a.sources, '[]'::jsonb)) s
				WHERE s->>'name' = $5
				LIMIT 1
			) p ON true
			WHERE link.schedule_id = $1
			  AND a.type IN ('Table', 'View')
			  AND `+match+`
			  AND COALESCE(a.metadata->>'schema', '') <> ALL($3)`+where+`
		), `+counted+`, used AS (
			SELECT of, max(queries) AS queries FROM (
				SELECT c.of, sum(t.queries) AS queries FROM counted c JOIN data_query_table_stats_hourly t ON t.mrn = c.mrn
				WHERE t.bucket >= $4 GROUP BY c.of, c.mrn
			) q GROUP BY of
		)
		SELECT a.mrn, a.id, COALESCE(a.name, ''), a.type, COALESCE(a.metadata->>'schema', ''),
		       COALESCE(NULLIF(a.user_description, ''), a.description, ''), COALESCE(a.tags, '{}'),
		       COALESCE(u.queries, 0), COALESCE(a.metadata, '{}'::jsonb) || COALESCE(a.props, '{}'::jsonb)
		FROM listed a
		CROSS JOIN LATERAL (SELECT ((SELECT jsonb_object_agg(of, queries) FROM used)->>a.mrn)::numeric AS queries) u
		ORDER BY `+order+fmt.Sprintf(`
		LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, nil, fmt.Errorf("listing source tables: %w", err)
	}
	defer rows.Close()

	tables := []SourceTable{}
	meta := map[string]map[string]any{}
	for rows.Next() {
		var t SourceTable
		var m map[string]any
		if err := rows.Scan(&t.MRN, &t.AssetID, &t.Name, &t.Type, &t.Schema, &t.Description, &t.Tags, &t.Queries, &m); err != nil {
			return nil, nil, fmt.Errorf("scanning source table: %w", err)
		}
		tables = append(tables, t)
		meta[t.MRN] = m
	}
	return tables, meta, rows.Err()
}

// Partition is a table that holds a part of another's rows.
type Partition struct {
	// Asset has its ID, name and MRN, with its tags, descriptions and schema when they are asked for.
	Asset asset.Asset
	// Marked is set when it has glossary terms or something written on its columns.
	Marked bool
}

func (r *PostgresRepository) PartitionsOf(ctx context.Context, assetIDs []string) (map[string][]Partition, error) {
	return PartitionsOf(ctx, r.db, assetIDs, false)
}

// PartitionsOf lists the catalogued partitions of those of some tables that are partitioned, however many levels down. described also gives what is said of them.
func PartitionsOf(ctx context.Context, db *pgxpool.Pool, assetIDs []string, described bool) (map[string][]Partition, error) {
	rows, err := db.Query(ctx, `
		WITH RECURSIVE part AS (
			SELECT a.id AS of, e.target_mrn AS mrn
			FROM assets a JOIN lineage_edges e ON e.source_mrn = a.mrn AND e.type = 'CONTAINS'
			WHERE a.id = ANY($1) AND a.metadata ? 'partition_key'
			UNION
			SELECT part.of, e.target_mrn FROM part JOIN lineage_edges e ON e.source_mrn = part.mrn AND e.type = 'CONTAINS'
		)
		SELECT part.of, a.id, a.name, a.mrn, COALESCE(a.providers, '{}'), COALESCE(a.tags, '{}'),
		       CASE WHEN $2 THEN a.description END, CASE WHEN $2 THEN a.user_description END, CASE WHEN $2 THEN a.schema END,
		       $2 AND (EXISTS (SELECT 1 FROM asset_terms t WHERE t.asset_id = a.id) OR EXISTS (SELECT 1 FROM asset_field_annotations f WHERE f.asset_id = a.id))
		FROM part JOIN assets a ON a.mrn = part.mrn`, assetIDs, described)
	if err != nil {
		return nil, fmt.Errorf("listing partitions: %w", err)
	}
	defer rows.Close()
	out := map[string][]Partition{}
	for rows.Next() {
		var of string
		var p Partition
		if err := rows.Scan(&of, &p.Asset.ID, &p.Asset.Name, &p.Asset.MRN, &p.Asset.Providers, &p.Asset.Tags, &p.Asset.Description, &p.Asset.UserDescription, &p.Asset.Schema, &p.Marked); err != nil {
			return nil, fmt.Errorf("reading a partition: %w", err)
		}
		out[of] = append(out[of], p)
	}
	return out, rows.Err()
}

// SourceDatabases names the databases a source's catalogued tables are in, reading its plugin's own properties before the merged metadata as ListSourceTables does.
func (r *PostgresRepository) SourceDatabases(ctx context.Context, sourceID, sourceLabel string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT COALESCE(p.props->>'database', a.metadata->>'database')
		FROM asset_schedules link
		JOIN assets a ON a.id = link.asset_id
		LEFT JOIN LATERAL (
			SELECT s->'properties' AS props
			FROM jsonb_array_elements(COALESCE(a.sources, '[]'::jsonb)) s
			WHERE s->>'name' = $2
			LIMIT 1
		) p ON true
		WHERE link.schedule_id = $1
		  AND a.type IN ('Table', 'View', 'Materialized View', 'Source')
		  AND COALESCE(p.props->>'database', a.metadata->>'database', '') <> ''
		  AND COALESCE(a.metadata->>'schema', '') <> ALL($3)`, sourceID, sourceLabel, systemSchemas)
	if err != nil {
		return nil, fmt.Errorf("listing source databases: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// QueryableSourcesForAsset names the queryable sources whose pipelines catalogued the asset, most recently linked first.
func (r *PostgresRepository) QueryableSourcesForAsset(ctx context.Context, assetID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT s.name
		FROM asset_schedules link
		JOIN ingestion_schedules s ON s.id = link.schedule_id
		WHERE link.asset_id = $1 AND s.queryable
		ORDER BY link.updated_at DESC, s.name`, assetID)
	if err != nil {
		return nil, fmt.Errorf("finding sources for asset: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SourcesWithTables returns the sources among ids that catalog at least one table the condition admits.
func (r *PostgresRepository) SourcesWithTables(ctx context.Context, ids []string, assets func(idExpr string, next int) (string, []any)) ([]string, error) {
	cond, condArgs := assets("a.id", 3)
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT link.schedule_id::text
		FROM asset_schedules link
		JOIN assets a ON a.id = link.asset_id
		WHERE link.schedule_id::text = ANY($1) AND a.type IN ('Table', 'View')
		  AND COALESCE(a.metadata->>'schema', '') <> ALL($2)
		  AND `+cond, append([]any{ids, systemSchemas}, condArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("finding sources with visible tables: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SourceActivity fills in each source's catalogued table count and recent
// query activity.
func (r *PostgresRepository) SourceActivity(ctx context.Context, sources []*Source) error {
	if len(sources) == 0 {
		return nil
	}
	ids := make([]string, len(sources))
	names := make([]string, len(sources))
	byID := map[string]*Source{}
	byName := map[string]*Source{}
	for i, s := range sources {
		ids[i], names[i] = s.ID, s.Name
		byID[s.ID], byName[s.Name] = s, s
	}

	rows, err := r.db.Query(ctx, `
		SELECT link.schedule_id::text, count(*)
		FROM asset_schedules link
		JOIN assets a ON a.id = link.asset_id
		WHERE link.schedule_id::text = ANY($1) AND a.type IN ('Table', 'View')
		  AND COALESCE(a.metadata->>'schema', '') <> ALL($2)
		GROUP BY link.schedule_id`, ids, systemSchemas)
	if err != nil {
		return fmt.Errorf("counting source tables: %w", err)
	}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return err
		}
		if source, ok := byID[id]; ok {
			source.TableCount = n
		}
	}
	rows.Close()

	// The week's count comes from the rollup; the last query time comes from
	// the log, one indexed lookup per source, so it is exact to the second.
	rows, err = r.db.Query(ctx, `
		SELECT n.name, COALESCE(w.queries, 0), l.started_at
		FROM unnest($1::text[]) AS n(name)
		LEFT JOIN (
			SELECT source_name, sum(queries) AS queries FROM data_query_stats_hourly
			WHERE source_name = ANY($1) AND bucket >= $2 GROUP BY source_name
		) w ON w.source_name = n.name
		LEFT JOIN LATERAL (
			SELECT started_at FROM data_queries
			WHERE source_name = n.name AND principal_type <> '`+PrincipalMarmot+`'
			ORDER BY started_at DESC LIMIT 1
		) l ON true`, names, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		return fmt.Errorf("loading source activity: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var week int64
		var last *time.Time
		if err := rows.Scan(&name, &week, &last); err != nil {
			return err
		}
		if source, ok := byName[name]; ok {
			source.QueriesLastWeek = week
			source.LastQueriedAt = last
		}
	}
	return rows.Err()
}

// maxSourceTables bounds how many tables are listed at once.
const maxSourceTables = 1000

// ListSourceTables lists the catalogued tables a source can reach, busiest
// first, each with a statement that previews it.
func (s *service) ListSourceTables(ctx context.Context, principal auth.Principal, sourceName, search string, limit int) ([]SourceTable, error) {
	if limit <= 0 {
		limit = 25
	}
	tables, err := s.sourceTables(ctx, principal, sourceName, SourceTablesFilter{Search: strings.TrimSpace(search), Limit: min(limit, maxSourceTables), Queried: true})
	if errors.Is(err, ErrSourceNotFound) {
		return nil, s.explain(ctx, principal, sourceName, err)
	}
	if err != nil {
		return nil, err
	}
	return s.newFirst(ctx, principal, tables), nil
}

// viewable leaves out the tables that a principal may not view, but for those they could list before a source's other databases were.
func (s *service) viewable(ctx context.Context, principal auth.Principal, tables []SourceTable, before func(SourceTable) bool) ([]SourceTable, error) {
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.AssetID
	}
	seen, err := s.opts.Sight.Sees(ctx, principal, ids)
	if err != nil {
		return nil, fmt.Errorf("reading what may be viewed: %w", err)
	}
	return slices.DeleteFunc(tables, func(t SourceTable) bool { return !seen[t.AssetID] && !before(t) }), nil
}

// newFirst says of the tables listed which are replaced, and puts what replaces one before it.
func (s *service) newFirst(ctx context.Context, principal auth.Principal, tables []SourceTable) []SourceTable {
	if s.opts.Replaced == nil || len(tables) == 0 {
		return tables
	}
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.AssetID
	}
	replaced, err := s.opts.Replaced(ctx, principal, ids)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read which of a source's tables are replaced")
		return tables
	}
	for i := range tables {
		tables[i].Replaced = replaced[tables[i].AssetID]
	}
	return asset.NewFirst(tables, func(t SourceTable) string { return t.AssetID }, replaced)
}

// AssetPreview is how to preview one catalogued table: the source to run it against and the statement in that source's dialect.
type AssetPreview struct {
	Source    string `json:"source"`
	Statement string `json:"statement"`
} // @name QueryAssetPreview

// PreviewAsset finds a queryable source the principal may use that reaches the asset, and the statement that previews it there, so a table is never previewed with a name its engine cannot resolve.
func (s *service) PreviewAsset(ctx context.Context, principal auth.Principal, assetID string) (*AssetPreview, error) {
	names, err := s.repo.QueryableSourcesForAsset(ctx, assetID)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		tables, err := s.sourceTables(ctx, principal, name, SourceTablesFilter{AssetID: assetID, Limit: 1, Queried: true})
		if errors.Is(err, ErrSourceNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(tables) > 0 && tables[0].SampleStatement != "" {
			return &AssetPreview{Source: name, Statement: tables[0].SampleStatement}, nil
		}
	}
	return nil, ErrSourceNotFound
}

// sourceTables lists a source's tables as the principal may see them, each with its preview statement; filter.SourceID and the dialect fields are filled in here.
func (s *service) sourceTables(ctx context.Context, principal auth.Principal, sourceName string, filter SourceTablesFilter) ([]SourceTable, error) {
	source, err := s.sources.GetQueryableSource(ctx, sourceName)
	if err != nil {
		return nil, err
	}
	filter.SourceID = source.ID
	if principal != nil {
		visibility, err := s.authorizer.Visible(ctx, principal)
		if err != nil {
			return nil, err
		}
		if !visibility.coversSource(source.ID) {
			// A source the principal can reach no table of is reported as missing, so its name is not confirmed to someone who may not query it.
			if visibility.Assets == nil {
				return nil, ErrSourceNotFound
			}
			reachable, err := s.repo.SourcesWithTables(ctx, []string{source.ID}, visibility.Assets)
			if err != nil {
				return nil, err
			}
			if len(reachable) == 0 {
				return nil, ErrSourceNotFound
			}
			filter.Assets = visibility.Assets
		}
	}
	locator, known := sourceTableLocators[source.PluginID]
	apart, usual, limit := false, "", filter.Limit
	if known {
		filter.SourceLabel = locator.label
		filter.Required = locator.required
		// A served source keeps no config, since its plugin runs elsewhere, and its schedule link is the only scoping there is.
		if locator.metadata != nil && len(source.Config) > 0 {
			filter.Metadata = locator.metadata(source.Config)
			if locator.database != nil && locator.database.named(source.Config) == "" {
				found, err := s.repo.SourceDatabases(ctx, source.ID, locator.label)
				if err != nil {
					return nil, err
				}
				databases := reachable(source.Config, found)
				usual = locator.database.choose(source.Config, databases)
				if filter.Queried {
					filter.EveryDatabase = locator.database.each
				}
				if apart = filter.EveryDatabase && len(databases) > 1; apart {
					filter.Metadata, filter.Databases = nil, databases
				} else {
					filter.Metadata = map[string]string{"database": usual}
				}
			}
		}
	}

	if known && locator.bare != nil && len(source.Config) > 0 {
		filter.First = locator.bare(source.Config)
	}
	bare := filter.First
	if apart && filter.Queried {
		// A name alone means the table in the usual database, where that has one
		bare = make([]map[string]string, len(filter.First))
		for i, place := range filter.First {
			bare[i] = maps.Clone(place)
			bare[i]["database"] = usual
		}
		filter.First = slices.Concat(bare, filter.First)
	}
	narrowed := false
	if apart && filter.Queried && principal != nil {
		everything, err := s.opts.Sight.SeesEverything(ctx, principal)
		if err != nil {
			return nil, fmt.Errorf("reading what may be viewed: %w", err)
		}
		if narrowed = !everything; narrowed {
			filter.Limit = maxTablesRead
		}
	}

	list := func() ([]SourceTable, map[string]map[string]any, error) {
		tables, meta, err := s.repo.ListSourceTables(ctx, filter)
		if err == nil && narrowed {
			tables, err = s.viewable(ctx, principal, tables, func(t SourceTable) bool { return metaString(meta[t.MRN], "database") == usual })
		}
		return tables, meta, err
	}
	tables, meta, err := list()
	if err != nil {
		return nil, err
	}
	if len(tables) == 0 && filter.Search != "" {
		// Nothing contains what was asked for, which a letter that is wrong is enough for, and a table that may not be viewed reads as one that isn't there
		filter.Alike, filter.Limit = true, alikeRead
		if tables, meta, err = list(); err != nil {
			return nil, err
		}
	}
	if filter.Alike {
		tables = closest(filter.Search, tables, limit)
	}
	tables = tables[:min(len(tables), limit)]
	markBare(tables, meta, bare)
	for i := range tables {
		tables[i].RowCount, tables[i].In = rowCountOf(meta[tables[i].MRN]), locator.in
		tables[i].place = [2]string{metaString(meta[tables[i].MRN], "schema"), cmp.Or(metaString(meta[tables[i].MRN], "table_name"), tables[i].Name)}
		if apart {
			tables[i].Database = metaString(meta[tables[i].MRN], "database")
		}
		if known {
			tables[i].SampleStatement = locator.statement(meta[tables[i].MRN], tables[i].Name)
			if apart && filter.Queried {
				tables[i].SampleStatement = previewStatement(quoteIdent(tables[i].Database) + "." + quoteIdent(tables[i].place[0]) + "." + quoteIdent(tables[i].place[1]))
			}
		} else {
			tables[i].SampleStatement = previewStatement(quoteIdent(tables[i].Name))
		}
	}
	return tables, nil
}
