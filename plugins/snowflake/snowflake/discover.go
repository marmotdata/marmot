package snowflake

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// discovery holds what one run has found so far. Every statement is a fixed template with a /* marmot:<name> */ marker; identifiers are always quoted exactly as Snowflake stores them.
type discovery struct {
	cfg *Config
	c   *client

	assets []pluginsdk.Asset
	stats  []pluginsdk.Statistic
	// at finds an asset in assets by kind and key, so tags, columns and dynamic table settings can be added to it.
	at map[string]int
	// columns holds each table-like object's columns, set on its asset once tags are read.
	columns map[string][]columnInfo
	edges   map[string]*pluginsdk.LineageEdge
	order   []string

	// streamSources, pipeFlows and taskPredecessors are lineage found during discovery, resolved once every object is known.
	streamSources    map[string]string
	pipeFlows        map[string][2]string
	taskPredecessors map[string][]string

	// keysErr is the first failure to read a schema's foreign keys.
	keysErr error
}

// columnInfo is a column as the asset's schema carries it, with the column's tags.
type columnInfo struct {
	pluginsdk.Column
	Tags map[string]any `json:"tags,omitempty"`
}

// Kinds that at indexes assets under. Tables and views share Snowflake's namespace within a schema, so they share a kind.
const (
	kindDatabase  = "database"
	kindSchema    = "schema"
	kindTable     = "table"
	kindStage     = "stage"
	kindPipe      = "pipe"
	kindStream    = "stream"
	kindTask      = "task"
	kindWarehouse = "warehouse"
)

func newDiscovery(cfg *Config, c *client) *discovery {
	return &discovery{
		cfg:              cfg,
		c:                c,
		at:               map[string]int{},
		columns:          map[string][]columnInfo{},
		edges:            map[string]*pluginsdk.LineageEdge{},
		streamSources:    map[string]string{},
		pipeFlows:        map[string][2]string{},
		taskPredecessors: map[string][]string{},
	}
}

func (d *discovery) run(ctx context.Context) error {
	databases, err := d.databases(ctx)
	if err != nil {
		return err
	}
	for _, db := range databases {
		if err := d.database(ctx, db); err != nil {
			return err
		}
	}
	if d.keysErr != nil {
		log.Warn().Err(d.keysErr).Msg("Some foreign keys could not be read, so their tables are catalogued without them")
	}
	if d.cfg.IncludeWarehouses {
		if err := d.warehouses(ctx); err != nil {
			return err
		}
	}
	if d.cfg.IncludeTags {
		if err := d.tags(ctx); err != nil {
			return err
		}
	}
	if err := d.setColumns(); err != nil {
		return err
	}
	d.discoveredLineage()
	if d.cfg.IncludeLineage {
		if err := d.objectDependencies(ctx); err != nil {
			return err
		}
		if err := d.accessHistory(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) result() *pluginsdk.DiscoveryResult {
	edges := make([]pluginsdk.LineageEdge, 0, len(d.order))
	for _, k := range d.order {
		edges = append(edges, *d.edges[k])
	}
	return &pluginsdk.DiscoveryResult{
		Assets:       d.assets,
		Lineage:      edges,
		Statistics:   d.stats,
		ZoneBindings: []pluginsdk.ZoneBinding{{Provider: provider, Host: d.cfg.zoneHost(), Zone: d.cfg.Zone}},
	}
}

// add appends an asset and indexes it under kind and key.
func (d *discovery) add(kind, key, assetType, name string, path []string, metadata map[string]any, comment string) *pluginsdk.Asset {
	mrnValue := d.cfg.assetMRN(assetType, path...)
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.cfg.Tags, metadata),
	}
	if comment != "" {
		asset.Description = &comment
	}
	d.assets = append(d.assets, asset)
	d.at[kind+"\x00"+key] = len(d.assets) - 1
	return &d.assets[len(d.assets)-1]
}

func (d *discovery) find(kind, key string) *pluginsdk.Asset {
	if i, ok := d.at[kind+"\x00"+key]; ok {
		return &d.assets[i]
	}
	return nil
}

func (d *discovery) mrnOf(kind, key string) string {
	if a := d.find(kind, key); a != nil {
		return *a.MRN
	}
	return ""
}

// link records a lineage edge once, merging column lineage into an edge already recorded.
func (d *discovery) link(source, target, edgeType string, columns ...pluginsdk.ColumnEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	k := source + "\x00" + target + "\x00" + edgeType
	if e, ok := d.edges[k]; ok {
		e.ColumnLineage = append(e.ColumnLineage, columns...)
		return
	}
	d.edges[k] = &pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType, ColumnLineage: columns}
	d.order = append(d.order, k)
}

func (d *discovery) stat(mrnValue, metric string, r row, column string) {
	if n, ok := r.num(column); ok {
		d.stats = append(d.stats, pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: metric, Value: float64(n)})
	}
}

// set adds a metadata value unless it is empty.
func set(m map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case nil:
		return
	}
	m[key] = value
}

func (d *discovery) query(ctx context.Context, name string, st statement) (*result, error) {
	res, err := d.c.exec(ctx, st)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	return res, nil
}

// databases lists the databases in scope with SHOW DATABASES, which needs no warehouse and lists every database the role can see.
func (d *discovery) databases(ctx context.Context) ([]string, error) {
	res, err := d.query(ctx, "databases", statement{SQL: "/* marmot:databases */ SHOW DATABASES"})
	if err != nil {
		return nil, err
	}
	var names []string
	err = res.each(func(r row) error {
		name := r.str("name")
		if name == "" || !d.cfg.wantDatabase(name) {
			return nil
		}
		names = append(names, name)
		m := map[string]any{"database": name}
		set(m, "owner", r.str("owner"))
		set(m, "comment", r.str("comment"))
		set(m, "kind", r.str("kind"))
		set(m, "origin", r.str("origin"))
		if n, ok := r.num("retention_time"); ok {
			m["retention_time"] = n
		}
		set(m, "created", r.time("created_on"))
		d.add(kindDatabase, name, typeDatabase, name, []string{name}, m, r.str("comment"))
		return nil
	})
	sort.Strings(names)
	return names, err
}

func (d *discovery) database(ctx context.Context, db string) error {
	schemas, err := d.schemata(ctx, db)
	if err != nil {
		return err
	}
	steps := []func(context.Context, string) error{d.tables, d.views, d.tableColumns}
	for _, step := range steps {
		if err := step(ctx, db); err != nil {
			return err
		}
	}
	for _, schema := range schemas {
		if err := d.primaryKeys(ctx, db, schema); err != nil {
			return err
		}
		d.foreignKeys(ctx, db, schema)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	optional := []struct {
		on   bool
		step func(context.Context, string) error
	}{
		{d.cfg.IncludeDynamicTables, d.dynamicTables},
		{d.cfg.IncludeStages, d.stages},
		{d.cfg.IncludePipes, d.pipes},
		{d.cfg.IncludeStreams, d.streams},
		{d.cfg.IncludeTasks, d.tasks},
		{d.cfg.IncludeFunctions, d.functions},
		{d.cfg.IncludeFunctions, d.procedures},
	}
	for _, o := range optional {
		if o.on {
			if err := o.step(ctx, db); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovery) schemata(ctx context.Context, db string) ([]string, error) {
	res, err := d.query(ctx, "schemas of "+db, statement{SQL: "/* marmot:schemata */ SELECT SCHEMA_NAME, SCHEMA_OWNER, IS_TRANSIENT, IS_MANAGED_ACCESS, CREATED, COMMENT FROM " +
		quote(db) + ".INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME <> 'INFORMATION_SCHEMA' ORDER BY SCHEMA_NAME"})
	if err != nil {
		return nil, err
	}
	var names []string
	dbMRN := d.mrnOf(kindDatabase, db)
	err = res.each(func(r row) error {
		name := r.str("SCHEMA_NAME")
		names = append(names, name)
		m := map[string]any{"database": db, "schema": name}
		set(m, "owner", r.str("SCHEMA_OWNER"))
		m["is_transient"] = r.yes("IS_TRANSIENT")
		m["is_managed_access"] = r.yes("IS_MANAGED_ACCESS")
		set(m, "comment", r.str("COMMENT"))
		set(m, "created", r.time("CREATED"))
		a := d.add(kindSchema, db+"\x00"+name, typeSchema, name, []string{db, name}, m, r.str("COMMENT"))
		d.link(dbMRN, *a.MRN, "CONTAINS")
		return nil
	})
	return names, err
}

// objectTypes maps INFORMATION_SCHEMA.TABLES.TABLE_TYPE to the asset type and the object_type metadata value. Views are read from INFORMATION_SCHEMA.VIEWS instead.
var objectTypes = map[string][2]string{
	"BASE TABLE":        {typeTable, "table"},
	"TEMPORARY TABLE":   {typeTable, "temporary_table"},
	"EXTERNAL TABLE":    {typeTable, "external_table"},
	"EVENT TABLE":       {typeTable, "event_table"},
	"MATERIALIZED VIEW": {typeView, "materialized_view"},
}

func (d *discovery) tables(ctx context.Context, db string) error {
	res, err := d.query(ctx, "tables of "+db, statement{SQL: "/* marmot:tables */ SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_OWNER, TABLE_TYPE, IS_TRANSIENT, IS_DYNAMIC, IS_ICEBERG, CLUSTERING_KEY, ROW_COUNT, BYTES, RETENTION_TIME, CREATED, COMMENT FROM " +
		quote(db) + ".INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA <> 'INFORMATION_SCHEMA' ORDER BY TABLE_SCHEMA, TABLE_NAME"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		kind, ok := objectTypes[strings.ToUpper(r.str("TABLE_TYPE"))]
		if !ok {
			return nil
		}
		assetType, objectType := kind[0], kind[1]
		switch {
		case r.yes("IS_DYNAMIC"):
			objectType = "dynamic_table"
		case r.yes("IS_ICEBERG"):
			objectType = "iceberg_table"
		}
		schema, name := r.str("TABLE_SCHEMA"), r.str("TABLE_NAME")
		m := map[string]any{"database": db, "schema": schema, "table_name": name, "object_type": objectType}
		set(m, "owner", r.str("TABLE_OWNER"))
		if assetType == typeTable {
			m["is_transient"] = r.yes("IS_TRANSIENT")
			set(m, "clustering_key", r.str("CLUSTERING_KEY"))
			if n, ok := r.num("RETENTION_TIME"); ok {
				m["retention_time"] = n
			}
		}
		set(m, "comment", r.str("COMMENT"))
		set(m, "created", r.time("CREATED"))
		a := d.add(kindTable, objectKey(db, schema, name), assetType, name, []string{db, schema, name}, m, r.str("COMMENT"))
		d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		if assetType == typeTable {
			d.stat(*a.MRN, "asset.row_count", r, "ROW_COUNT")
			d.stat(*a.MRN, "asset.size_bytes", r, "BYTES")
		}
		return nil
	})
}

func (d *discovery) views(ctx context.Context, db string) error {
	res, err := d.query(ctx, "views of "+db, statement{SQL: "/* marmot:views */ SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_OWNER, VIEW_DEFINITION, IS_SECURE, CREATED, COMMENT FROM " +
		quote(db) + ".INFORMATION_SCHEMA.VIEWS WHERE TABLE_SCHEMA <> 'INFORMATION_SCHEMA' ORDER BY TABLE_SCHEMA, TABLE_NAME"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		schema, name := r.str("TABLE_SCHEMA"), r.str("TABLE_NAME")
		key := objectKey(db, schema, name)
		a := d.find(kindTable, key)
		if a == nil {
			m := map[string]any{"database": db, "schema": schema, "table_name": name, "object_type": "view"}
			set(m, "owner", r.str("TABLE_OWNER"))
			set(m, "comment", r.str("COMMENT"))
			set(m, "created", r.time("CREATED"))
			a = d.add(kindTable, key, typeView, name, []string{db, schema, name}, m, r.str("COMMENT"))
			d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		}
		a.Metadata["is_secure"] = r.yes("IS_SECURE")
		if def := r.str("VIEW_DEFINITION"); def != "" {
			lang := "sql"
			a.Query, a.QueryLanguage = &def, &lang
		}
		return nil
	})
}

func (d *discovery) tableColumns(ctx context.Context, db string) error {
	res, err := d.query(ctx, "columns of "+db, statement{SQL: "/* marmot:columns */ SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, DATA_TYPE, CHARACTER_MAXIMUM_LENGTH, NUMERIC_PRECISION, NUMERIC_SCALE, IS_NULLABLE, COLUMN_DEFAULT, COMMENT FROM " +
		quote(db) + ".INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA <> 'INFORMATION_SCHEMA' ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		key := objectKey(db, r.str("TABLE_SCHEMA"), r.str("TABLE_NAME"))
		col := columnInfo{Column: pluginsdk.Column{
			Name:        r.str("COLUMN_NAME"),
			DataType:    dataType(r),
			Nullable:    r.yes("IS_NULLABLE"),
			Description: r.str("COMMENT"),
		}}
		if def := r.str("COLUMN_DEFAULT"); def != "" {
			col.Default = def
		}
		d.columns[key] = append(d.columns[key], col)
		return nil
	})
}

// dataType writes a column's type as Snowflake's DDL does: NUMBER with its precision and scale, and text with its length.
func dataType(r row) string {
	dt := strings.ToUpper(r.str("DATA_TYPE"))
	switch dt {
	case "NUMBER":
		if p, ok := r.num("NUMERIC_PRECISION"); ok {
			s, _ := r.num("NUMERIC_SCALE")
			return fmt.Sprintf("NUMBER(%d,%d)", p, s)
		}
	case "TEXT":
		if n, ok := r.num("CHARACTER_MAXIMUM_LENGTH"); ok {
			return fmt.Sprintf("VARCHAR(%d)", n)
		}
	}
	return dt
}

func (d *discovery) primaryKeys(ctx context.Context, db, schema string) error {
	res, err := d.query(ctx, "primary keys of "+db+"."+schema, statement{SQL: "/* marmot:primary_keys */ SHOW PRIMARY KEYS IN SCHEMA " + qualified(db, schema)})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		cols := d.columns[objectKey(db, schema, r.str("table_name"))]
		for i := range cols {
			if cols[i].Name == r.str("column_name") {
				cols[i].PrimaryKey = true
			}
		}
		return nil
	})
}

// dynamicTables adds each dynamic table's settings to its table asset.
func (d *discovery) dynamicTables(ctx context.Context, db string) error {
	res, err := d.query(ctx, "dynamic tables of "+db, statement{SQL: "/* marmot:dynamic_tables */ SHOW DYNAMIC TABLES IN DATABASE " + quote(db)})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		a := d.find(kindTable, objectKey(r.str("database_name"), r.str("schema_name"), r.str("name")))
		if a == nil {
			return nil
		}
		a.Metadata["object_type"] = "dynamic_table"
		set(a.Metadata, "target_lag", r.str("target_lag"))
		set(a.Metadata, "refresh_mode", r.str("refresh_mode"))
		set(a.Metadata, "warehouse", r.str("warehouse"))
		set(a.Metadata, "scheduling_state", r.str("scheduling_state"))
		if def := r.str("text"); def != "" {
			lang := "sql"
			a.Query, a.QueryLanguage = &def, &lang
		}
		return nil
	})
}

func (d *discovery) stages(ctx context.Context, db string) error {
	res, err := d.query(ctx, "stages of "+db, statement{SQL: "/* marmot:stages */ SHOW STAGES IN DATABASE " + quote(db)})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		schema, name := r.str("schema_name"), r.str("name")
		m := map[string]any{"database": db, "schema": schema, "stage_name": name}
		set(m, "stage_type", r.str("type"))
		set(m, "url", r.str("url"))
		set(m, "cloud", r.str("cloud"))
		set(m, "region", r.str("region"))
		set(m, "storage_integration", r.str("storage_integration"))
		set(m, "owner", r.str("owner"))
		set(m, "comment", r.str("comment"))
		set(m, "created", r.time("created_on"))
		a := d.add(kindStage, objectKey(db, schema, name), typeStage, name, []string{db, schema, name}, m, r.str("comment"))
		d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		return nil
	})
}

// copyInto finds the target table and source stage of a pipe's COPY INTO statement.
var copyInto = regexp.MustCompile(`(?is)\bCOPY\s+INTO\s+("(?:[^"]|"")+"|[A-Za-z_][\w$]*)((?:\.(?:"(?:[^"]|"")+"|[A-Za-z_][\w$]*))*).*?\bFROM\s+(?:\(.*?\bFROM\s+)?@("(?:[^"]|"")+"|[A-Za-z_][\w$]*)((?:\.(?:"(?:[^"]|"")+"|[A-Za-z_][\w$]*))*)`)

func (d *discovery) pipes(ctx context.Context, db string) error {
	res, err := d.query(ctx, "pipes of "+db, statement{SQL: "/* marmot:pipes */ SELECT PIPE_SCHEMA, PIPE_NAME, PIPE_OWNER, DEFINITION, IS_AUTOINGEST_ENABLED, NOTIFICATION_CHANNEL_NAME, PATTERN, CREATED, COMMENT FROM " +
		quote(db) + ".INFORMATION_SCHEMA.PIPES ORDER BY PIPE_SCHEMA, PIPE_NAME"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		schema, name := r.str("PIPE_SCHEMA"), r.str("PIPE_NAME")
		m := map[string]any{"database": db, "schema": schema, "pipe_name": name}
		set(m, "owner", r.str("PIPE_OWNER"))
		m["auto_ingest"] = r.yes("IS_AUTOINGEST_ENABLED")
		set(m, "pattern", r.str("PATTERN"))
		set(m, "comment", r.str("COMMENT"))
		set(m, "created", r.time("CREATED"))
		key := objectKey(db, schema, name)
		a := d.add(kindPipe, key, typePipe, name, []string{db, schema, name}, m, r.str("COMMENT"))
		d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		if def := r.str("DEFINITION"); def != "" {
			lang := "sql"
			a.Query, a.QueryLanguage = &def, &lang
			if g := copyInto.FindStringSubmatch(def); g != nil {
				d.pipeFlows[key] = [2]string{
					resolveSQLName(g[1]+g[2], db, schema),
					resolveSQLName(g[3]+g[4], db, schema),
				}
			}
		}
		return nil
	})
}

// resolveSQLName qualifies a name written in SQL text with the database and schema it was written in, folding unquoted parts to upper case as Snowflake does, and returns its objectKey.
func resolveSQLName(name, db, schema string) string {
	parts := splitSQLName(name)
	switch len(parts) {
	case 1:
		return objectKey(db, schema, parts[0])
	case 2:
		return objectKey(db, parts[0], parts[1])
	case 3:
		return objectKey(parts[0], parts[1], parts[2])
	}
	return ""
}

// splitSQLName splits a dotted name as written in SQL: quoted parts keep their case and unquoted parts are folded to upper case.
func splitSQLName(name string) []string {
	var parts []string
	for _, raw := range splitKeepingQuotes(name) {
		if strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) && len(raw) >= 2 {
			parts = append(parts, strings.ReplaceAll(raw[1:len(raw)-1], `""`, `"`))
		} else {
			parts = append(parts, strings.ToUpper(raw))
		}
	}
	return parts
}

func splitKeepingQuotes(name string) []string {
	var parts []string
	start, inQuotes := 0, false
	for i := 0; i < len(name); i++ {
		switch {
		case name[i] == '"':
			inQuotes = !inQuotes
		case name[i] == '.' && !inQuotes:
			parts = append(parts, name[start:i])
			start = i + 1
		}
	}
	return append(parts, name[start:])
}

func (d *discovery) streams(ctx context.Context, db string) error {
	res, err := d.query(ctx, "streams of "+db, statement{SQL: "/* marmot:streams */ SHOW STREAMS IN DATABASE " + quote(db)})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		schema, name := r.str("schema_name"), r.str("name")
		m := map[string]any{"database": db, "schema": schema, "stream_name": name}
		set(m, "owner", r.str("owner"))
		set(m, "source", r.str("table_name"))
		set(m, "source_type", r.str("source_type"))
		set(m, "stream_type", r.str("type"))
		set(m, "mode", r.str("mode"))
		set(m, "comment", r.str("comment"))
		set(m, "created", r.time("created_on"))
		key := objectKey(db, schema, name)
		a := d.add(kindStream, key, typeStream, name, []string{db, schema, name}, m, r.str("comment"))
		d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		if src := keyOf(r.str("table_name")); src != "" {
			d.streamSources[key] = src
		}
		return nil
	})
}

func (d *discovery) tasks(ctx context.Context, db string) error {
	res, err := d.query(ctx, "tasks of "+db, statement{SQL: "/* marmot:tasks */ SHOW TASKS IN DATABASE " + quote(db)})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		schema, name := r.str("schema_name"), r.str("name")
		m := map[string]any{"database": db, "schema": schema, "task_name": name}
		set(m, "owner", r.str("owner"))
		set(m, "warehouse", r.str("warehouse"))
		set(m, "schedule", r.str("schedule"))
		set(m, "state", r.str("state"))
		set(m, "condition", r.str("condition"))
		set(m, "comment", r.str("comment"))
		set(m, "created", r.time("created_on"))
		key := objectKey(db, schema, name)
		a := d.add(kindTask, key, typeTask, name, []string{db, schema, name}, m, r.str("comment"))
		d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		if def := r.str("definition"); def != "" {
			lang := "sql"
			a.Query, a.QueryLanguage = &def, &lang
		}
		if preds := r.str("predecessors"); preds != "" {
			var names []string
			if err := json.Unmarshal([]byte(preds), &names); err != nil {
				return fmt.Errorf("reading the predecessors of task %s.%s.%s: %w", db, schema, name, err)
			}
			for _, p := range names {
				if k := keyOf(p); k != "" {
					d.taskPredecessors[key] = append(d.taskPredecessors[key], k)
				}
			}
		}
		return nil
	})
}

func (d *discovery) functions(ctx context.Context, db string) error {
	return d.routines(ctx, db, "functions", typeFunction, "/* marmot:functions */ SELECT FUNCTION_SCHEMA AS ROUTINE_SCHEMA, FUNCTION_NAME AS ROUTINE_NAME, ARGUMENT_SIGNATURE, DATA_TYPE, FUNCTION_LANGUAGE AS ROUTINE_LANGUAGE, FUNCTION_OWNER AS ROUTINE_OWNER, IS_SECURE, IS_EXTERNAL, CREATED, COMMENT FROM "+
		quote(db)+".INFORMATION_SCHEMA.FUNCTIONS ORDER BY FUNCTION_SCHEMA, FUNCTION_NAME, ARGUMENT_SIGNATURE")
}

func (d *discovery) procedures(ctx context.Context, db string) error {
	return d.routines(ctx, db, "procedures", typeProcedure, "/* marmot:procedures */ SELECT PROCEDURE_SCHEMA AS ROUTINE_SCHEMA, PROCEDURE_NAME AS ROUTINE_NAME, ARGUMENT_SIGNATURE, DATA_TYPE, PROCEDURE_LANGUAGE AS ROUTINE_LANGUAGE, PROCEDURE_OWNER AS ROUTINE_OWNER, CREATED, COMMENT FROM "+
		quote(db)+".INFORMATION_SCHEMA.PROCEDURES ORDER BY PROCEDURE_SCHEMA, PROCEDURE_NAME, ARGUMENT_SIGNATURE")
}

// routines adds functions or procedures. Snowflake overloads them by argument types, so the asset name carries the argument signature.
func (d *discovery) routines(ctx context.Context, db, what, assetType, sql string) error {
	res, err := d.query(ctx, what+" of "+db, statement{SQL: sql})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		schema, routine := r.str("ROUTINE_SCHEMA"), r.str("ROUTINE_NAME")
		name := routine + r.str("ARGUMENT_SIGNATURE")
		m := map[string]any{"database": db, "schema": schema, "routine_name": routine}
		set(m, "signature", r.str("ARGUMENT_SIGNATURE"))
		set(m, "return_type", r.str("DATA_TYPE"))
		set(m, "language", r.str("ROUTINE_LANGUAGE"))
		set(m, "owner", r.str("ROUTINE_OWNER"))
		if assetType == typeFunction {
			m["is_secure"] = r.yes("IS_SECURE")
			m["is_external"] = r.yes("IS_EXTERNAL")
		}
		set(m, "comment", r.str("COMMENT"))
		set(m, "created", r.time("CREATED"))
		a := d.add(strings.ToLower(assetType), objectKey(db, schema, name), assetType, name, []string{db, schema, name}, m, r.str("COMMENT"))
		d.link(d.mrnOf(kindSchema, db+"\x00"+schema), *a.MRN, "CONTAINS")
		return nil
	})
}

func (d *discovery) warehouses(ctx context.Context) error {
	res, err := d.query(ctx, "warehouses", statement{SQL: "/* marmot:warehouses */ SHOW WAREHOUSES"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		name := r.str("name")
		m := map[string]any{"warehouse_name": name}
		set(m, "warehouse_type", r.str("type"))
		set(m, "size", r.str("size"))
		for _, k := range []string{"min_cluster_count", "max_cluster_count", "auto_suspend"} {
			if n, ok := r.num(k); ok {
				m[k] = n
			}
		}
		if v := r.str("auto_resume"); v != "" {
			m["auto_resume"] = r.yes("auto_resume")
		}
		set(m, "scaling_policy", r.str("scaling_policy"))
		if rm := r.str("resource_monitor"); rm != "null" {
			set(m, "resource_monitor", rm)
		}
		set(m, "owner", r.str("owner"))
		set(m, "comment", r.str("comment"))
		set(m, "created", r.time("created_on"))
		d.add(kindWarehouse, name, typeWarehouse, name, []string{name}, m, r.str("comment"))
		return nil
	})
}

// tags reads object and column tags from ACCOUNT_USAGE.TAG_REFERENCES, which lists every tag in the account in one statement, and adds each to its asset's metadata or column under the tag's full name.
func (d *discovery) tags(ctx context.Context) error {
	res, err := d.query(ctx, "tags", statement{SQL: "/* marmot:tag_references */ SELECT TAG_DATABASE, TAG_SCHEMA, TAG_NAME, TAG_VALUE, OBJECT_DATABASE, OBJECT_SCHEMA, OBJECT_NAME, DOMAIN, COLUMN_NAME FROM SNOWFLAKE.ACCOUNT_USAGE.TAG_REFERENCES WHERE OBJECT_DELETED IS NULL ORDER BY TAG_DATABASE, TAG_SCHEMA, TAG_NAME, OBJECT_DATABASE, OBJECT_SCHEMA, OBJECT_NAME, COLUMN_NAME"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		tag := strings.Join([]string{r.str("TAG_DATABASE"), r.str("TAG_SCHEMA"), r.str("TAG_NAME")}, ".")
		value := r.str("TAG_VALUE")
		db, schema, name := r.str("OBJECT_DATABASE"), r.str("OBJECT_SCHEMA"), r.str("OBJECT_NAME")
		var a *pluginsdk.Asset
		switch strings.ToUpper(r.str("DOMAIN")) {
		case "DATABASE":
			a = d.find(kindDatabase, name)
		case "SCHEMA":
			a = d.find(kindSchema, db+"\x00"+name)
		case "TABLE":
			a = d.find(kindTable, objectKey(db, schema, name))
		case "STAGE":
			a = d.find(kindStage, objectKey(db, schema, name))
		case "PIPE":
			a = d.find(kindPipe, objectKey(db, schema, name))
		case "STREAM":
			a = d.find(kindStream, objectKey(db, schema, name))
		case "TASK":
			a = d.find(kindTask, objectKey(db, schema, name))
		case "WAREHOUSE":
			a = d.find(kindWarehouse, name)
		case "COLUMN":
			cols := d.columns[objectKey(db, schema, name)]
			for i := range cols {
				if cols[i].Name == r.str("COLUMN_NAME") {
					if cols[i].Tags == nil {
						cols[i].Tags = map[string]any{}
					}
					cols[i].Tags[tag] = value
				}
			}
			return nil
		}
		if a == nil {
			return nil
		}
		tags, _ := a.Metadata["tags"].(map[string]any)
		if tags == nil {
			tags = map[string]any{}
			a.Metadata["tags"] = tags
		}
		tags[tag] = value
		return nil
	})
}

// setColumns sets each table and view's columns on its asset.
func (d *discovery) setColumns() error {
	for key, cols := range d.columns {
		a := d.find(kindTable, key)
		if a == nil {
			continue
		}
		if err := pluginsdk.SetColumns(a, cols); err != nil {
			return fmt.Errorf("attaching columns to %s: %w", *a.MRN, err)
		}
	}
	return nil
}

// discoveredLineage adds the lineage read with the objects themselves: a stream reads its source table, a pipe loads its stage into its table, and a task runs after its predecessors.
func (d *discovery) discoveredLineage() {
	for _, k := range sortedKeys(d.streamSources) {
		d.link(d.tableOrStage(d.streamSources[k]), d.mrnOf(kindStream, k), "FEEDS")
	}
	for _, k := range sortedKeys(d.pipeFlows) {
		pipe := d.mrnOf(kindPipe, k)
		d.link(d.mrnOf(kindStage, d.pipeFlows[k][1]), pipe, "FEEDS")
		d.link(pipe, d.mrnOf(kindTable, d.pipeFlows[k][0]), "PRODUCES")
	}
	for _, k := range sortedKeys(d.taskPredecessors) {
		for _, p := range d.taskPredecessors[k] {
			d.link(d.mrnOf(kindTask, p), d.mrnOf(kindTask, k), "DEPENDS_ON")
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (d *discovery) tableOrStage(key string) string {
	if m := d.mrnOf(kindTable, key); m != "" {
		return m
	}
	return d.mrnOf(kindStage, key)
}

// objectDependencies adds a DEPENDS_ON edge from every object a view, materialised view or dynamic table references to it, from ACCOUNT_USAGE.OBJECT_DEPENDENCIES. Objects outside the catalogued databases are left out.
func (d *discovery) objectDependencies(ctx context.Context) error {
	res, err := d.query(ctx, "object dependencies", statement{SQL: "/* marmot:object_dependencies */ SELECT REFERENCED_DATABASE, REFERENCED_SCHEMA, REFERENCED_OBJECT_NAME, REFERENCING_DATABASE, REFERENCING_SCHEMA, REFERENCING_OBJECT_NAME FROM SNOWFLAKE.ACCOUNT_USAGE.OBJECT_DEPENDENCIES ORDER BY REFERENCED_DATABASE, REFERENCED_SCHEMA, REFERENCED_OBJECT_NAME, REFERENCING_DATABASE, REFERENCING_SCHEMA, REFERENCING_OBJECT_NAME"})
	if err != nil {
		return err
	}
	return res.each(func(r row) error {
		from := d.mrnOf(kindTable, objectKey(r.str("REFERENCED_DATABASE"), r.str("REFERENCED_SCHEMA"), r.str("REFERENCED_OBJECT_NAME")))
		to := d.mrnOf(kindTable, objectKey(r.str("REFERENCING_DATABASE"), r.str("REFERENCING_SCHEMA"), r.str("REFERENCING_OBJECT_NAME")))
		if from != "" && to != "" {
			d.link(from, to, "DEPENDS_ON")
		}
		return nil
	})
}

// accessHistory adds lineage from the writes in ACCOUNT_USAGE.ACCESS_HISTORY over the lookback: a FEEDS edge from each object a statement read to each object it wrote, with column lineage from the written columns' direct sources. A write a task made is drawn through the task instead: what it read FEEDS the task, and the task PRODUCES what it wrote.
func (d *discovery) accessHistory(ctx context.Context) error {
	days := strconv.Itoa(d.cfg.LineageLookbackDays)
	window := "DATEADD(day, -" + days + ", CURRENT_TIMESTAMP())"
	res, err := d.query(ctx, "access history", statement{SQL: "/* marmot:access_history */ WITH PAIRS AS (SELECT DISTINCT ah.QUERY_ID, src.value:\"objectName\"::VARCHAR AS SOURCE_NAME, tgt.value:\"objectName\"::VARCHAR AS TARGET_NAME FROM SNOWFLAKE.ACCOUNT_USAGE.ACCESS_HISTORY ah, LATERAL FLATTEN(input => ah.DIRECT_OBJECTS_ACCESSED) src, LATERAL FLATTEN(input => ah.OBJECTS_MODIFIED) tgt WHERE ah.QUERY_START_TIME >= " +
		window + ") SELECT DISTINCT p.SOURCE_NAME, p.TARGET_NAME, th.DATABASE_NAME AS TASK_DATABASE, th.SCHEMA_NAME AS TASK_SCHEMA, th.NAME AS TASK_NAME FROM PAIRS p LEFT JOIN SNOWFLAKE.ACCOUNT_USAGE.TASK_HISTORY th ON th.QUERY_ID = p.QUERY_ID ORDER BY 1, 2, 3, 4, 5"})
	if err != nil {
		return err
	}
	type pair struct{ source, target string }
	var direct []pair
	seen := map[pair]bool{}
	err = res.each(func(r row) error {
		source, target := d.tableOrStage(keyOf(r.str("SOURCE_NAME"))), d.mrnOf(kindTable, keyOf(r.str("TARGET_NAME")))
		if source == "" || target == "" || source == target {
			return nil
		}
		if task := r.str("TASK_NAME"); task != "" {
			if taskMRN := d.mrnOf(kindTask, objectKey(r.str("TASK_DATABASE"), r.str("TASK_SCHEMA"), task)); taskMRN != "" {
				d.link(source, taskMRN, "FEEDS")
				d.link(taskMRN, target, "PRODUCES")
				return nil
			}
		}
		if !seen[pair{source, target}] {
			seen[pair{source, target}] = true
			direct = append(direct, pair{source, target})
		}
		return nil
	})
	if err != nil {
		return err
	}

	res, err = d.query(ctx, "column lineage", statement{SQL: "/* marmot:column_lineage */ SELECT DISTINCT tgt.value:\"objectName\"::VARCHAR AS TARGET_NAME, col.value:\"columnName\"::VARCHAR AS TARGET_COLUMN, src.value:\"objectName\"::VARCHAR AS SOURCE_NAME, src.value:\"columnName\"::VARCHAR AS SOURCE_COLUMN FROM SNOWFLAKE.ACCOUNT_USAGE.ACCESS_HISTORY ah, LATERAL FLATTEN(input => ah.OBJECTS_MODIFIED) tgt, LATERAL FLATTEN(input => tgt.value:\"columns\") col, LATERAL FLATTEN(input => col.value:\"directSources\") src WHERE ah.QUERY_START_TIME >= " +
		window + " ORDER BY 1, 2, 3, 4"})
	if err != nil {
		return err
	}
	// sources collects, for each direct edge, the source columns each target column is made from.
	sources := map[pair]map[string][]string{}
	err = res.each(func(r row) error {
		p := pair{d.tableOrStage(keyOf(r.str("SOURCE_NAME"))), d.mrnOf(kindTable, keyOf(r.str("TARGET_NAME")))}
		if p.source == "" || p.target == "" || p.source == p.target || r.str("SOURCE_COLUMN") == "" || r.str("TARGET_COLUMN") == "" {
			return nil
		}
		if sources[p] == nil {
			sources[p] = map[string][]string{}
		}
		sources[p][r.str("TARGET_COLUMN")] = append(sources[p][r.str("TARGET_COLUMN")], r.str("SOURCE_COLUMN"))
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range direct {
		var columns []pluginsdk.ColumnEdge
		for _, to := range sortedKeys(sources[p]) {
			from := sources[p][to]
			sort.Strings(from)
			columns = append(columns, pluginsdk.ColumnEdge{FromColumns: from, ToColumn: to})
		}
		d.link(p.source, p.target, "FEEDS", columns...)
	}
	return nil
}
