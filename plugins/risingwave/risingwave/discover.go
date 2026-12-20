package risingwave

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// systemSchemas hold RisingWave's own catalog, which is never catalogued.
const systemSchemaList = `'pg_catalog', 'information_schema', 'rw_catalog'`

type databaseInfo struct {
	name                string
	owner               string
	resourceGroup       string
	barrierIntervalMs   sql.NullInt64
	checkpointFrequency sql.NullInt64
}

// listDatabases returns the databases the user can see. RisingWave keeps one catalog per database, so each is visited on its own connection.
func listDatabases(ctx context.Context, conn *pgx.Conn) ([]databaseInfo, error) {
	rows, err := conn.Query(ctx, `
		SELECT d.name, COALESCE(u.name, ''), COALESCE(d.resource_group, ''), d.barrier_interval_ms::bigint, d.checkpoint_frequency
		FROM rw_catalog.rw_databases d
		LEFT JOIN rw_catalog.rw_users u ON u.id = d.owner
		ORDER BY d.name`)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	defer rows.Close()
	var out []databaseInfo
	for rows.Next() {
		var d databaseInfo
		if err := rows.Scan(&d.name, &d.owner, &d.resourceGroup, &d.barrierIntervalMs, &d.checkpointFrequency); err != nil {
			return nil, fmt.Errorf("reading a database row: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	return out, nil
}

// relationKinds maps RisingWave's relation_type to the asset type and object_type a relation is catalogued as.
var relationKinds = map[string]struct{ assetType, objectType, label string }{
	"table":             {"Table", "table", "table"},
	"materialized view": {"Materialized View", "materialized_view", "materialized view"},
	"view":              {"View", "view", "view"},
	"source":            {"Source", "source", "source"},
	"sink":              {"Sink", "sink", "sink"},
	"index":             {"Index", "index", "index"},
}

// relation is one user object in a database, as the catalog describes it.
type relation struct {
	id           int32
	name         string
	schema       string
	relationType string
	owner        string
	definition   string

	appendOnly    *bool
	connector     string
	format        string
	rowEncode     string
	shared        *bool
	sinkType      string
	targetTable   string
	associatedTo  int32
	props         map[string]string
	comment       string
	columns       []map[string]any
	connectorFrom *relation
}

type discovery struct {
	cfg     *Config
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	seen    map[string]bool
}

func (d *discovery) link(source, target, edgeType string) {
	key := source + "\x00" + target + "\x00" + edgeType
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	if d.seen[key] {
		return
	}
	d.seen[key] = true
	d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// database catalogues one database: the database itself, its user objects, the dependencies between them and the external systems its sources and sinks reach.
func (d *discovery) database(ctx context.Context, conn *pgx.Conn, db databaseInfo) error {
	dbMRN := assetMRN(d.cfg, "Database", db.name)
	meta := map[string]any{"host": d.cfg.Host, "port": d.cfg.Port, "database": db.name}
	if db.owner != "" {
		meta["owner"] = db.owner
	}
	if db.resourceGroup != "" {
		meta["resource_group"] = db.resourceGroup
	}
	if db.barrierIntervalMs.Valid {
		meta["barrier_interval_ms"] = db.barrierIntervalMs.Int64
	}
	if db.checkpointFrequency.Valid {
		meta["checkpoint_frequency"] = db.checkpointFrequency.Int64
	}
	d.add(db.name, dbMRN, "Database", nil, meta, nil)

	rels, err := readRelations(ctx, conn)
	if err != nil {
		return err
	}
	if err := readDetails(ctx, conn, rels); err != nil {
		return err
	}
	if err := readComments(ctx, conn, rels); err != nil {
		return err
	}
	if d.cfg.IncludeColumns {
		if err := readColumns(ctx, conn, rels); err != nil {
			return err
		}
	}

	ids := make([]int32, 0, len(rels))
	for id := range rels {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	// A table created WITH a connector has a source of its own in the catalog; the table is what users see, so the source's settings move onto it.
	for _, id := range ids {
		r := rels[id]
		if r.relationType == "source" && r.associatedTo != 0 {
			if t, ok := rels[r.associatedTo]; ok {
				t.connectorFrom = r
			}
			delete(rels, id)
		}
	}

	mrns := map[int32]string{}
	for _, id := range ids {
		r, ok := rels[id]
		if !ok {
			continue
		}
		kind := relationKinds[r.relationType]
		m := assetMRN(d.cfg, kind.assetType, db.name, r.schema, r.name)
		mrns[id] = m
		desc := fmt.Sprintf("RisingWave %s %s.%s in database %s", kind.label, r.schema, r.name, db.name)
		var schema map[string]string
		// An index's columns repeat its table's, so only tables, views, sources and sinks carry them.
		if d.cfg.IncludeColumns && len(r.columns) > 0 && r.relationType != "index" {
			b, err := json.Marshal(r.columns)
			if err != nil {
				return fmt.Errorf("encoding the columns of %s.%s: %w", r.schema, r.name, err)
			}
			schema = map[string]string{"columns": string(b)}
		}
		d.add(r.name, m, kind.assetType, &desc, d.relationMetadata(db.name, r), schema)
		d.link(dbMRN, m, "CONTAINS")
	}

	// Dependencies: an upstream relation feeds every materialized view, view, sink or index built on it.
	deps, err := readDepends(ctx, conn)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		up, okUp := mrns[dep[1]]
		down, okDown := mrns[dep[0]]
		if okUp && okDown && up != down {
			d.link(up, down, "DEPENDS_ON")
		}
	}

	for _, id := range ids {
		r, ok := rels[id]
		if !ok {
			continue
		}
		switch r.relationType {
		case "source":
			if ds, ok := connectorDataset(r.connector, r.props); ok {
				d.link(datasetMRN(ds, d.cfg.ConnectorZones), mrns[id], "FEEDS")
			}
		case "table":
			if src := r.connectorFrom; src != nil {
				if ds, ok := connectorDataset(src.connector, src.props); ok {
					d.link(datasetMRN(ds, d.cfg.ConnectorZones), mrns[id], "FEEDS")
				}
			}
		case "sink":
			if r.targetTable != "" {
				// A sink into a table names the table alone; it is linked when exactly one table in the database has that name.
				if target, ok := uniqueTable(rels, r.targetTable); ok {
					d.link(mrns[id], mrns[target], "PRODUCES")
				}
				continue
			}
			if ds, ok := connectorDataset(r.connector, r.props); ok {
				d.link(mrns[id], datasetMRN(ds, d.cfg.ConnectorZones), "PRODUCES")
			}
		}
	}

	if d.cfg.IncludeFunctions {
		if err := d.functions(ctx, conn, db.name, dbMRN); err != nil {
			return err
		}
	}
	return nil
}

func uniqueTable(rels map[int32]*relation, name string) (int32, bool) {
	var found int32
	n := 0
	for id, r := range rels {
		if r.relationType == "table" && r.name == name {
			found, n = id, n+1
		}
	}
	return found, n == 1
}

func (d *discovery) add(name, m, assetType string, desc *string, meta map[string]any, schema map[string]string) {
	n := name
	d.assets = append(d.assets, pluginsdk.Asset{
		Name:        &n,
		MRN:         &m,
		Type:        assetType,
		Providers:   []string{provider},
		Description: desc,
		Metadata:    meta,
		Schema:      schema,
		Tags:        pluginsdk.InterpolateTags(d.cfg.Tags, meta),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: meta,
			Priority:   1,
		}},
	})
}

func (d *discovery) relationMetadata(db string, r *relation) map[string]any {
	meta := map[string]any{
		"host":        d.cfg.Host,
		"port":        d.cfg.Port,
		"database":    db,
		"schema":      r.schema,
		"table_name":  r.name,
		"object_type": relationKinds[r.relationType].objectType,
	}
	set := func(k, v string) {
		if v != "" {
			meta[k] = v
		}
	}
	set("owner", r.owner)
	set("comment", r.comment)
	// Source and sink definitions carry every WITH property, passwords included, so only materialized view, view and index definitions are kept.
	switch r.relationType {
	case "materialized view", "view", "index":
		set("definition", r.definition)
	}
	if r.appendOnly != nil {
		meta["append_only"] = *r.appendOnly
	}
	connector, format, encode, props := r.connector, r.format, r.rowEncode, r.props
	if r.connectorFrom != nil {
		connector, format, encode, props = r.connectorFrom.connector, r.connectorFrom.format, r.connectorFrom.rowEncode, r.connectorFrom.props
	}
	set("connector", strings.ToLower(connector))
	set("format", format)
	set("row_encode", encode)
	if r.shared != nil {
		meta["shared"] = *r.shared
	}
	set("sink_type", r.sinkType)
	set("target_table", r.targetTable)
	if len(props) > 0 {
		if public := publicView(props); len(public) > 0 {
			meta["connector_properties"] = public
		}
	}
	return meta
}

// readRelations lists the user objects of the connected database, leaving out streaming jobs that are still being created, which either appear on a later run or are cancelled.
func readRelations(ctx context.Context, conn *pgx.Conn) (map[int32]*relation, error) {
	rows, err := conn.Query(ctx, `
		SELECT r.id, r.name, s.name, r.relation_type, COALESCE(u.name, ''), COALESCE(r.definition, '')
		FROM rw_catalog.rw_relations r
		JOIN rw_catalog.rw_schemas s ON s.id = r.schema_id
		LEFT JOIN rw_catalog.rw_users u ON u.id = r.owner
		WHERE s.name NOT IN (`+systemSchemaList+`)
		  AND r.relation_type IN ('table', 'materialized view', 'view', 'source', 'sink', 'index')
		  AND r.id NOT IN (SELECT id FROM rw_catalog.rw_streaming_jobs WHERE status <> 'CREATED')
		ORDER BY r.id`)
	if err != nil {
		return nil, fmt.Errorf("listing relations: %w", err)
	}
	defer rows.Close()
	out := map[int32]*relation{}
	for rows.Next() {
		r := &relation{}
		if err := rows.Scan(&r.id, &r.name, &r.schema, &r.relationType, &r.owner, &r.definition); err != nil {
			return nil, fmt.Errorf("reading a relation row: %w", err)
		}
		out[r.id] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing relations: %w", err)
	}
	return out, nil
}

// readDetails adds what each kind of relation records beyond its name and definition.
func readDetails(ctx context.Context, conn *pgx.Conn, rels map[int32]*relation) error {
	scanAll := func(what, query string, scan func(pgx.Rows) error) error {
		rows, err := conn.Query(ctx, query)
		if err != nil {
			return fmt.Errorf("reading %s: %w", what, err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return fmt.Errorf("reading %s: %w", what, err)
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("reading %s: %w", what, err)
		}
		return nil
	}

	appendOnly := func(rows pgx.Rows) error {
		var id int32
		var ao bool
		if err := rows.Scan(&id, &ao); err != nil {
			return err
		}
		if r, ok := rels[id]; ok {
			r.appendOnly = &ao
		}
		return nil
	}
	if err := scanAll("tables", `SELECT id, append_only FROM rw_catalog.rw_tables`, appendOnly); err != nil {
		return err
	}
	if err := scanAll("materialized views", `SELECT id, append_only FROM rw_catalog.rw_materialized_views`, appendOnly); err != nil {
		return err
	}
	if err := scanAll("sources", `
		SELECT id, COALESCE(connector, ''), COALESCE(format, ''), COALESCE(row_encode, ''), COALESCE(associated_table_id, 0), is_shared, COALESCE(connector_props::varchar, '')
		FROM rw_catalog.rw_sources`, func(rows pgx.Rows) error {
		var id, assoc int32
		var connector, format, encode, props string
		var shared sql.NullBool
		if err := rows.Scan(&id, &connector, &format, &encode, &assoc, &shared, &props); err != nil {
			return err
		}
		r, ok := rels[id]
		if !ok {
			return nil
		}
		parsed, err := parseProperties(props)
		if err != nil {
			return fmt.Errorf("properties of source %s: %w", r.name, err)
		}
		r.connector, r.format, r.rowEncode, r.associatedTo, r.props = connector, trimEnum(format, "FORMAT_TYPE_"), trimEnum(encode, "ENCODE_TYPE_"), assoc, parsed
		if shared.Valid && assoc == 0 {
			v := shared.Bool
			r.shared = &v
		}
		return nil
	}); err != nil {
		return err
	}
	if err := scanAll("sinks", `
		SELECT id, COALESCE(connector, ''), COALESCE(sink_type, ''), COALESCE(target_table_name, ''), COALESCE(connector_props::varchar, '')
		FROM rw_catalog.rw_sinks`, func(rows pgx.Rows) error {
		var id int32
		var connector, sinkType, target, props string
		if err := rows.Scan(&id, &connector, &sinkType, &target, &props); err != nil {
			return err
		}
		r, ok := rels[id]
		if !ok {
			return nil
		}
		parsed, err := parseProperties(props)
		if err != nil {
			return fmt.Errorf("properties of sink %s: %w", r.name, err)
		}
		r.connector, r.sinkType, r.targetTable, r.props = connector, trimEnum(sinkType, "SINK_TYPE_"), target, parsed
		return nil
	}); err != nil {
		return err
	}
	return nil
}

// trimEnum turns a catalog enum such as FORMAT_TYPE_PLAIN into plain.
func trimEnum(v, prefix string) string {
	return strings.ToLower(strings.TrimPrefix(v, prefix))
}

func readComments(ctx context.Context, conn *pgx.Conn, rels map[int32]*relation) error {
	rows, err := conn.Query(ctx, `
		SELECT objoid, description FROM rw_catalog.rw_description
		WHERE objsubid IS NULL AND description IS NOT NULL AND description <> ''`)
	if err != nil {
		return fmt.Errorf("reading comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var desc string
		if err := rows.Scan(&id, &desc); err != nil {
			return fmt.Errorf("reading comments: %w", err)
		}
		if r, ok := rels[id]; ok {
			r.comment = desc
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading comments: %w", err)
	}
	return nil
}

// readColumns adds each relation's visible columns in order. Hidden columns, such as _row_id and _rw_timestamp, are RisingWave's own.
func readColumns(ctx context.Context, conn *pgx.Conn, rels map[int32]*relation) error {
	rows, err := conn.Query(ctx, `
		SELECT c.relation_id, c.name, c.data_type, c.is_nullable, c.is_primary_key, COALESCE(d.description, '')
		FROM rw_catalog.rw_columns c
		LEFT JOIN rw_catalog.rw_description d ON d.objoid = c.relation_id AND d.objsubid = c."position"
		WHERE NOT c.is_hidden
		ORDER BY c.relation_id, c."position"`)
	if err != nil {
		return fmt.Errorf("reading columns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var name, dataType, comment string
		var nullable, pk bool
		if err := rows.Scan(&id, &name, &dataType, &nullable, &pk, &comment); err != nil {
			return fmt.Errorf("reading columns: %w", err)
		}
		r, ok := rels[id]
		if !ok {
			continue
		}
		col := map[string]any{"column_name": name, "data_type": dataType, "is_nullable": nullable, "is_primary_key": pk}
		if comment != "" {
			col["comment"] = comment
		}
		r.columns = append(r.columns, col)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading columns: %w", err)
	}
	return nil
}

// readDepends returns each dependency as (dependent, upstream).
func readDepends(ctx context.Context, conn *pgx.Conn) ([][2]int32, error) {
	rows, err := conn.Query(ctx, `SELECT objid, refobjid FROM rw_catalog.rw_depend ORDER BY objid, refobjid`)
	if err != nil {
		return nil, fmt.Errorf("reading dependencies: %w", err)
	}
	defer rows.Close()
	var out [][2]int32
	for rows.Next() {
		var dep [2]int32
		if err := rows.Scan(&dep[0], &dep[1]); err != nil {
			return nil, fmt.Errorf("reading dependencies: %w", err)
		}
		out = append(out, dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading dependencies: %w", err)
	}
	return out, nil
}

// functions catalogues user-defined functions. Overloads share a name, so the argument types are part of the asset name.
func (d *discovery) functions(ctx context.Context, conn *pgx.Conn, db, dbMRN string) error {
	types := map[int32]string{}
	trows, err := conn.Query(ctx, `SELECT id, name FROM rw_catalog.rw_types`)
	if err != nil {
		return fmt.Errorf("reading types: %w", err)
	}
	for trows.Next() {
		var id int32
		var name string
		if err := trows.Scan(&id, &name); err != nil {
			trows.Close()
			return fmt.Errorf("reading types: %w", err)
		}
		types[id] = name
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return fmt.Errorf("reading types: %w", err)
	}
	typeName := func(id int32) string {
		if n, ok := types[id]; ok {
			return n
		}
		return strconv.Itoa(int(id))
	}

	rows, err := conn.Query(ctx, `
		SELECT f.name, s.name, COALESCE(u.name, ''), COALESCE(f.type, ''), COALESCE(f.language, ''), COALESCE(f.link, ''),
		       array_to_string(f.arg_type_ids, ','), COALESCE(f.return_type_id, 0)
		FROM rw_catalog.rw_functions f
		JOIN rw_catalog.rw_schemas s ON s.id = f.schema_id
		LEFT JOIN rw_catalog.rw_users u ON u.id = f.owner
		WHERE s.name NOT IN (`+systemSchemaList+`)
		ORDER BY s.name, f.name, f.id`)
	if err != nil {
		return fmt.Errorf("reading functions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, schema, owner, kind, language, link, args string
		var ret int32
		if err := rows.Scan(&name, &schema, &owner, &kind, &language, &link, &args, &ret); err != nil {
			return fmt.Errorf("reading functions: %w", err)
		}
		var argNames []string
		for _, a := range strings.Split(args, ",") {
			if a == "" {
				continue
			}
			n, err := strconv.ParseInt(a, 10, 32)
			if err != nil {
				return fmt.Errorf("reading the arguments of function %s: %w", name, err)
			}
			argNames = append(argNames, typeName(int32(n)))
		}
		signature := name + "(" + strings.Join(argNames, ",") + ")"
		meta := map[string]any{
			"host": d.cfg.Host, "port": d.cfg.Port, "database": db, "schema": schema,
			"function_name": name, "signature": signature, "language": strings.ToLower(language), "kind": strings.ToLower(kind),
		}
		if ret != 0 {
			meta["return_type"] = typeName(ret)
		}
		if owner != "" {
			meta["owner"] = owner
		}
		if link = stripURL(link); link != "" {
			meta["link"] = link
		}
		m := assetMRN(d.cfg, "Function", db, schema, signature)
		desc := fmt.Sprintf("RisingWave function %s.%s in database %s", schema, signature, db)
		d.add(signature, m, "Function", &desc, meta, nil)
		d.link(dbMRN, m, "CONTAINS")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading functions: %w", err)
	}
	return nil
}
