package redshift

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsredshift "github.com/aws/aws-sdk-go-v2/service/redshift"
	"github.com/aws/aws-sdk-go-v2/service/redshiftserverless"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// systemSchemas are Redshift's own schemas, never catalogued.
var systemSchemas = []string{
	"information_schema", "pg_catalog", "pg_internal", "pg_automv", "pg_auto_copy", "pg_mv", "pg_s3", "pg_toast", "catalog_history",
}

// mvStoragePrefix starts the name of the table Redshift keeps a materialised view's rows in, next to the view itself.
const mvStoragePrefix = "mv_tbl__"

// Every statement starts with a comment naming it, so an operator reading the query history can tell what Marmot ran and why.
var (
	sqlDatabases = `/* marmot:databases */ SELECT database_name, database_type FROM svv_redshift_databases ORDER BY database_name`

	sqlTables = `/* marmot:tables */ SELECT database_name, schema_name, table_name, table_type, remarks FROM svv_redshift_tables` +
		` WHERE schema_name NOT IN (` + sqlList(systemSchemas) + `) AND schema_name NOT LIKE 'pg_temp_%'` +
		` ORDER BY database_name, schema_name, table_name`

	sqlColumns = `/* marmot:columns */ SELECT database_name, schema_name, table_name, column_name, ordinal_position, data_type, column_default, is_nullable, encoding, distkey, sortkey, remarks FROM svv_redshift_columns` +
		` WHERE schema_name NOT IN (` + sqlList(systemSchemas) + `) AND schema_name NOT LIKE 'pg_temp_%'` +
		` ORDER BY database_name, schema_name, table_name, ordinal_position`

	sqlRelations = `/* marmot:relations */ SELECT c.oid, n.nspname, c.relname, c.releffectivediststyle FROM pg_class_info c JOIN pg_namespace n ON n.oid = c.relnamespace` +
		` WHERE c.relkind = 'r' AND n.nspname NOT IN (` + sqlList(systemSchemas) + `) ORDER BY n.nspname, c.relname`

	// The catalogue tables are the leader node's and any user may read them. conkey and confkey pair a key's columns by position, and Redshift cannot unnest them there.
	sqlForeignKeys = `/* marmot:foreign_keys */ SELECT n.nspname, c.relname, con.conname, a.attname, fn.nspname, fc.relname, fa.attname, con.oid FROM pg_catalog.pg_constraint con` +
		` JOIN pg_catalog.pg_class c ON c.oid = con.conrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace` +
		` JOIN pg_catalog.pg_class fc ON fc.oid = con.confrelid JOIN pg_catalog.pg_namespace fn ON fn.oid = fc.relnamespace` +
		` CROSS JOIN pg_catalog.generate_series(1, 32) AS pos(n)` +
		` JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = con.conkey[pos.n]` +
		` JOIN pg_catalog.pg_attribute fa ON fa.attrelid = con.confrelid AND fa.attnum = con.confkey[pos.n]` +
		` WHERE con.contype = 'f' AND n.nspname NOT IN (` + sqlList(systemSchemas) + `) ORDER BY n.nspname, c.relname, con.conname, con.oid, pos.n`

	sqlMaterializedViews = `/* marmot:materialized_views */ SELECT "schema", name, autorefresh, autorewrite FROM stv_mv_info WHERE db_name = current_database() ORDER BY "schema", name`

	sqlViewDefinitions = `/* marmot:view_definitions */ SELECT schemaname, viewname, definition FROM pg_views` +
		` WHERE schemaname NOT IN (` + sqlList(systemSchemas) + `) ORDER BY schemaname, viewname`

	// The dependencies Redshift records for a view, whose definition leaves out the schemas on the login's search path. A late-binding view has none.
	sqlViewReads = `/* marmot:view_reads */ SELECT DISTINCT vn.nspname, v.relname, rn.nspname, r.relname FROM pg_catalog.pg_rewrite w` +
		` JOIN pg_catalog.pg_class v ON v.oid = w.ev_class JOIN pg_catalog.pg_namespace vn ON vn.oid = v.relnamespace` +
		` JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_rewrite'::regclass AND d.objid = w.oid AND d.refclassid = 'pg_catalog.pg_class'::regclass` +
		` JOIN pg_catalog.pg_class r ON r.oid = d.refobjid JOIN pg_catalog.pg_namespace rn ON rn.oid = r.relnamespace` +
		` WHERE r.oid <> v.oid AND vn.nspname NOT IN (` + sqlList(systemSchemas) + `) ORDER BY 1, 2, 3, 4`

	sqlLateBindingColumns = `/* marmot:late_binding_columns */ SELECT view_schema, view_name, col_name, col_type, col_num` +
		` FROM pg_get_late_binding_view_cols() cols(view_schema name, view_name name, col_name name, col_type varchar, col_num int)` +
		` ORDER BY view_schema, view_name, col_num`

	sqlExternalSchemas = `/* marmot:external_schemas */ SELECT schemaname, databasename, eskind FROM svv_external_schemas ORDER BY schemaname`

	sqlExternalTables = `/* marmot:external_tables */ SELECT schemaname, tablename, location, input_format, serialization_lib FROM svv_external_tables ORDER BY schemaname, tablename`

	sqlExternalColumns = `/* marmot:external_columns */ SELECT schemaname, tablename, columnname, external_type, columnnum, part_key, is_nullable FROM svv_external_columns ORDER BY schemaname, tablename, columnnum`
)

// sqlTableLineage reads which tables one statement scanned while inserting into another, over the last days of query history.
func sqlTableLineage(days int) string {
	return `/* marmot:table_lineage */ SELECT DISTINCT r.table_id, w.table_id FROM sys_query_detail w` +
		` JOIN sys_query_detail r ON r.query_id = w.query_id AND r.table_id <> w.table_id` +
		` WHERE w.step_name = 'insert' AND r.step_name = 'scan' AND w.start_time > DATEADD(day, -` + strconv.Itoa(days) + `, GETDATE())` +
		` ORDER BY 1, 2`
}

// esKindDataCatalog is svv_external_schemas.eskind for a schema backed by the Glue Data Catalog.
const esKindDataCatalog = 1

// discovery is one run over the cluster or workgroup.
type discovery struct {
	config *Config
	cl     *clients
	run    *runner

	assets   []pluginsdk.Asset
	lineage  []pluginsdk.LineageEdge
	bindings []pluginsdk.ZoneBinding
	seenEdge map[string]bool
	// keysErr is the first database whose foreign keys could not be read.
	keysErr error
}

type objectKey struct{ database, schema, name string }

func (k objectKey) String() string { return k.database + "." + k.schema + "." + k.name }

// object is a table, view or external table being assembled from several statements.
type object struct {
	key       objectKey
	assetType string
	metadata  map[string]any
	columns   []map[string]any
	comment   string
	// definition is a view's SQL.
	definition string
	// reads are the tables Redshift recorded that a view reads, or none if it recorded nothing.
	reads []objectKey
	mrn   string
	// tableID is the table's oid in its database, which query history names tables by.
	tableID int64
}

func (d *discovery) discover(ctx context.Context) (*pluginsdk.DiscoveryResult, error) {
	d.seenEdge = map[string]bool{}
	parent, err := d.discoverParent(ctx)
	if err != nil {
		return nil, err
	}

	dbs, err := d.read(ctx, d.config.Database, sqlDatabases)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	type db struct{ name, kind string }
	var databases []db
	for _, r := range dbs.rows {
		r := row(r)
		name, kind := r.str(0), strings.ToLower(r.str(1))
		// Only databases in this namespace and datashare databases hold tables the plugin can read; the auto-mounted data catalog and system databases are left out.
		if (kind != "local" && kind != "shared") || !d.config.wantDatabase(name) {
			continue
		}
		databases = append(databases, db{name: name, kind: kind})
	}

	objects := map[objectKey]*object{}
	kinds := map[string]string{}
	for _, b := range databases {
		kinds[b.name] = b.kind
		m := d.config.assetMRN(databaseType, b.name)
		meta := map[string]any{"database": b.name, "database_type": b.kind}
		d.addAsset(b.name, m, databaseType, nil, meta, nil)
		d.addEdge(parent, m, "CONTAINS", nil)
	}

	// Tables and columns of every database come from views that span them all, so datashare databases, which the Data API cannot connect to, are read too.
	tables, err := d.read(ctx, d.config.Database, sqlTables)
	if err != nil {
		return nil, fmt.Errorf("listing tables: %w", err)
	}
	for _, r := range tables.rows {
		r := row(r)
		key := objectKey{r.str(0), r.str(1), r.str(2)}
		if _, ok := kinds[key.database]; !ok || slices.Contains(d.config.ExcludeSchemas, key.schema) || strings.HasPrefix(key.name, mvStoragePrefix) {
			continue
		}
		var assetType, objectType string
		switch strings.ToUpper(r.str(3)) {
		case "TABLE":
			assetType, objectType = tableType, "table"
		case "VIEW":
			assetType, objectType = viewType, "view"
		default:
			// External tables come from svv_external_tables with their location; anything else is not a relation the plugin knows.
			continue
		}
		o := &object{key: key, assetType: assetType, comment: r.str(4), metadata: map[string]any{
			"database": key.database, "schema": key.schema, "table_name": key.name, "object_type": objectType, "database_type": kinds[key.database],
		}}
		objects[key] = o
	}

	if d.config.IncludeColumns {
		cols, err := d.read(ctx, d.config.Database, sqlColumns)
		if err != nil {
			return nil, fmt.Errorf("reading columns: %w", err)
		}
		for _, r := range cols.rows {
			r := row(r)
			o := objects[objectKey{r.str(0), r.str(1), r.str(2)}]
			if o == nil {
				continue
			}
			col := map[string]any{"column_name": r.str(3), "data_type": r.str(5), "is_nullable": r.bool(7)}
			if !r.null(6) {
				col["column_default"] = r.str(6)
			}
			if enc := r.str(8); enc != "" && !strings.EqualFold(enc, "none") {
				col["encoding"] = enc
			}
			if r.bool(9) {
				col["dist_key"] = true
				o.metadata["dist_key"] = r.str(3)
			}
			if pos := r.int(10); pos != 0 {
				col["sort_key_position"] = pos
			}
			if c := r.str(11); c != "" {
				col["comment"] = c
			}
			o.columns = append(o.columns, col)
		}
		for _, o := range objects {
			setSortKeys(o)
		}
	}

	external := map[objectKey]*externalTable{}
	gone := map[string]bool{}
	for _, b := range databases {
		if b.kind != "local" {
			continue
		}
		ext, err := d.discoverLocal(ctx, b.name, objects)
		if err != nil && d.isGone(ctx, b.name) {
			d.leaveOut(b.name, objects)
			gone[b.name] = true
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("database %s: %w", b.name, err)
		}
		for _, e := range ext {
			if slices.Contains(d.config.ExcludeSchemas, e.object.key.schema) {
				continue
			}
			external[e.object.key] = e
			objects[e.object.key] = e.object
		}
	}

	if d.keysErr != nil {
		log.Warn().Err(d.keysErr).Msg("Some foreign keys could not be read, so their tables are catalogued without them")
	}

	order := make([]objectKey, 0, len(objects))
	for k := range objects {
		order = append(order, k)
	}
	slices.SortFunc(order, func(a, b objectKey) int { return strings.Compare(a.String(), b.String()) })
	for _, k := range order {
		o := objects[k]
		o.mrn = d.config.assetMRN(o.assetType, k.database, k.schema, k.name)
		if o.comment != "" {
			o.metadata["comment"] = o.comment
		}
		var description *string
		if o.comment != "" {
			description = aws.String(o.comment)
		}
		schema := map[string]string{}
		if len(o.columns) > 0 {
			raw, err := json.Marshal(o.columns)
			if err != nil {
				return nil, fmt.Errorf("encoding the columns of %s: %w", k, err)
			}
			schema["columns"] = string(raw)
		}
		d.addAsset(k.name, o.mrn, o.assetType, description, o.metadata, schema)
		if definition := strings.TrimSpace(o.definition); showsSecret(definition) {
			log.Info().Str("view", k.String()).Msg("The view's SQL is left out, as it shows a password or a key")
		} else if definition != "" {
			a, language := &d.assets[len(d.assets)-1], "sql"
			a.Query, a.QueryLanguage = &definition, &language
		}
		d.addEdge(d.config.assetMRN(databaseType, k.database), o.mrn, "CONTAINS", nil)
	}

	for _, k := range order {
		if e := external[k]; e != nil {
			d.externalLineage(e)
		}
	}
	if d.config.DiscoverViewLineage {
		d.viewLineage(ctx, objects, order)
	}
	if d.config.TableLineage {
		for _, b := range databases {
			if b.kind != "local" || gone[b.name] {
				continue
			}
			if err := d.tableLineage(ctx, b.name, objects); err != nil && !d.isGone(ctx, b.name) {
				return nil, fmt.Errorf("database %s: reading query history for table lineage: %w", b.name, err)
			}
		}
	}

	return &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: d.lineage, ZoneBindings: d.bindings}, nil
}

// read runs one of discovery's statements, again when it failed because a relation it had listed was dropped before Redshift looked at it. The next one no longer lists it.
func (d *discovery) read(ctx context.Context, database, sql string) (*result, error) {
	for tries := 1; ; tries++ {
		res, err := d.run.query(ctx, database, sql, nil, 0)
		if tries == 3 || !errors.Is(err, errStatement) || !strings.Contains(err.Error(), "could not open relation with OID") {
			return res, err
		}
	}
}

// isGone reports whether a database that could not be read is no longer in Redshift's list, read again. Where the list can't be read it isn't, so the run still fails.
func (d *discovery) isGone(ctx context.Context, database string) bool {
	res, err := d.read(ctx, d.config.Database, sqlDatabases)
	return err == nil && !slices.ContainsFunc(res.rows, func(r []any) bool { return row(r).str(0) == database })
}

// leaveOut takes a database that was dropped during the run out of what was found so far.
func (d *discovery) leaveOut(database string, objects map[objectKey]*object) {
	log.Info().Str("database", database).Msg("Database was dropped during the run")
	m := d.config.assetMRN(databaseType, database)
	d.assets = slices.DeleteFunc(d.assets, func(a pluginsdk.Asset) bool { return *a.MRN == m })
	d.lineage = slices.DeleteFunc(d.lineage, func(e pluginsdk.LineageEdge) bool { return e.Target == m })
	maps.DeleteFunc(objects, func(k objectKey, _ *object) bool { return k.database == database })
}

// setSortKeys records a table's sort key columns in order, and whether the key is compound or interleaved, which Redshift marks with negative positions.
func setSortKeys(o *object) {
	type key struct {
		pos  int64
		name string
	}
	var keys []key
	interleaved := false
	for _, c := range o.columns {
		pos, ok := c["sort_key_position"].(int64)
		if !ok {
			continue
		}
		if pos < 0 {
			interleaved = true
			pos = -pos
		}
		keys = append(keys, key{pos, c["column_name"].(string)})
	}
	if len(keys) == 0 {
		return
	}
	slices.SortFunc(keys, func(a, b key) int { return int(a.pos - b.pos) })
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	o.metadata["sort_keys"] = names
	o.metadata["sort_key_type"] = "compound"
	if interleaved {
		o.metadata["sort_key_type"] = "interleaved"
	}
}

var distStyles = map[int64]string{0: "EVEN", 1: "KEY", 8: "ALL", 10: "AUTO(ALL)", 11: "AUTO(EVEN)", 12: "AUTO(KEY)"}

// discoverLocal reads what only a connection to the database itself shows: distribution styles, materialised views, view definitions, late-binding view columns and Spectrum external tables.
func (d *discovery) discoverLocal(ctx context.Context, database string, objects map[objectKey]*object) ([]*externalTable, error) {
	rels, err := d.read(ctx, database, sqlRelations)
	if err != nil {
		return nil, fmt.Errorf("reading distribution styles: %w", err)
	}
	for _, r := range rels.rows {
		r := row(r)
		if o := objects[objectKey{database, r.str(1), r.str(2)}]; o != nil {
			o.tableID = r.int(0)
			if style, ok := distStyles[r.int(3)]; ok {
				o.metadata["dist_style"] = style
			}
		}
	}

	d.foreignKeys(ctx, database, objects)

	mvs, err := d.read(ctx, database, sqlMaterializedViews)
	if err != nil {
		return nil, fmt.Errorf("reading materialised views: %w", err)
	}
	for _, r := range mvs.rows {
		r := row(r)
		if o := objects[objectKey{database, r.str(0), r.str(1)}]; o != nil {
			o.assetType = viewType
			o.metadata["object_type"] = "materialized_view"
			o.metadata["auto_refresh"] = r.bool(2)
			o.metadata["auto_rewrite"] = r.bool(3)
		}
	}

	if d.config.DiscoverViewLineage {
		defs, err := d.read(ctx, database, sqlViewDefinitions)
		if err != nil {
			return nil, fmt.Errorf("reading view definitions: %w", err)
		}
		for _, r := range defs.rows {
			r := row(r)
			if o := objects[objectKey{database, r.str(0), r.str(1)}]; o != nil {
				o.definition = r.str(2)
				if lateBinding(o.definition) && o.metadata["object_type"] == "view" {
					o.metadata["object_type"] = "late_binding_view"
				}
			}
		}
		if err := d.viewReads(ctx, database, objects); err != nil {
			log.Warn().Err(err).Str("database", database).Msg("The dependencies of views could not be read, so their lineage follows their SQL alone")
		}
	}

	if d.config.IncludeColumns {
		// A late-binding view's columns are resolved only when it is queried, so Redshift lists them through a function rather than with other columns.
		lbc, err := d.read(ctx, database, sqlLateBindingColumns)
		if err != nil {
			return nil, fmt.Errorf("reading late-binding view columns: %w", err)
		}
		for _, r := range lbc.rows {
			r := row(r)
			o := objects[objectKey{database, r.str(0), r.str(1)}]
			if o == nil {
				continue
			}
			o.metadata["object_type"] = "late_binding_view"
			o.columns = append(o.columns, map[string]any{"column_name": r.str(2), "data_type": r.str(3)})
		}
	}

	if !d.config.IncludeExternalTables {
		return nil, nil
	}
	return d.discoverExternal(ctx, database, objects)
}

// lateBinding reports whether a view definition was created WITH NO SCHEMA BINDING.
func lateBinding(definition string) bool {
	return strings.Contains(strings.Join(strings.Fields(strings.ToLower(definition)), " "), "with no schema binding")
}

// externalTable is a Spectrum external table and what its lineage needs.
type externalTable struct {
	object       *object
	location     string
	glueDatabase string
	glueBacked   bool
}

func (d *discovery) discoverExternal(ctx context.Context, database string, objects map[objectKey]*object) ([]*externalTable, error) {
	schemas, err := d.read(ctx, database, sqlExternalSchemas)
	if err != nil {
		return nil, fmt.Errorf("reading external schemas: %w", err)
	}
	type extSchema struct {
		glueDatabase string
		kind         int64
	}
	ext := map[string]extSchema{}
	for _, r := range schemas.rows {
		r := row(r)
		ext[r.str(0)] = extSchema{glueDatabase: r.str(1), kind: r.int(2)}
	}
	if len(ext) == 0 {
		return nil, nil
	}
	// svv_redshift_tables may list external tables too; they are catalogued from here, with their location, and only once.
	for k := range objects {
		if _, ok := ext[k.schema]; ok && k.database == database {
			delete(objects, k)
		}
	}

	tables, err := d.read(ctx, database, sqlExternalTables)
	if err != nil {
		return nil, fmt.Errorf("reading external tables: %w", err)
	}
	var out []*externalTable
	byKey := map[objectKey]*externalTable{}
	for _, r := range tables.rows {
		r := row(r)
		s, ok := ext[r.str(0)]
		if !ok {
			continue
		}
		key := objectKey{database, r.str(0), r.str(1)}
		meta := map[string]any{
			"database": database, "schema": key.schema, "table_name": key.name, "object_type": "external_table", "database_type": "local",
			"external_database": s.glueDatabase,
		}
		for k, i := range map[string]int{"location": 2, "input_format": 3, "serialization_lib": 4} {
			if v := r.str(i); v != "" {
				meta[k] = v
			}
		}
		e := &externalTable{
			object:       &object{key: key, assetType: tableType, metadata: meta},
			location:     r.str(2),
			glueDatabase: s.glueDatabase,
			glueBacked:   s.kind == esKindDataCatalog,
		}
		byKey[key] = e
		out = append(out, e)
	}

	if d.config.IncludeColumns && len(out) > 0 {
		cols, err := d.read(ctx, database, sqlExternalColumns)
		if err != nil {
			return nil, fmt.Errorf("reading external columns: %w", err)
		}
		for _, r := range cols.rows {
			r := row(r)
			e := byKey[objectKey{database, r.str(0), r.str(1)}]
			if e == nil {
				continue
			}
			col := map[string]any{"column_name": r.str(2), "data_type": r.str(3), "is_nullable": r.bool(6)}
			if pk := r.int(5); pk > 0 {
				col["partition_key_position"] = pk
				keys, _ := e.object.metadata["partition_keys"].([]string)
				e.object.metadata["partition_keys"] = append(keys, r.str(2))
			}
			e.object.columns = append(e.object.columns, col)
		}
	}
	return out, nil
}

// discoverParent reads the cluster or workgroup the config names and catalogues it, returning its MRN.
func (d *discovery) discoverParent(ctx context.Context) (string, error) {
	if d.config.ClusterIdentifier != "" {
		return d.discoverCluster(ctx)
	}
	return d.discoverWorkgroup(ctx)
}

func (d *discovery) discoverCluster(ctx context.Context) (string, error) {
	out, err := d.cl.clusters.DescribeClusters(ctx, &awsredshift.DescribeClustersInput{ClusterIdentifier: aws.String(d.config.ClusterIdentifier)})
	if err != nil {
		return "", fmt.Errorf("describing cluster %s: %w", d.config.ClusterIdentifier, err)
	}
	if len(out.Clusters) != 1 {
		return "", fmt.Errorf("describing cluster %s: AWS returned %d clusters", d.config.ClusterIdentifier, len(out.Clusters))
	}
	c := out.Clusters[0]
	id := str(c.ClusterIdentifier)
	// The cluster's status and pending changes move all the time, so they are left out; what is kept changes only when someone changes the cluster.
	meta := map[string]any{"cluster_identifier": id}
	setStr(meta, "node_type", c.NodeType)
	setStr(meta, "cluster_version", c.ClusterVersion)
	setStr(meta, "db_name", c.DBName)
	setStr(meta, "vpc_id", c.VpcId)
	setStr(meta, "availability_zone", c.AvailabilityZone)
	setStr(meta, "namespace_arn", c.ClusterNamespaceArn)
	if c.NumberOfNodes != nil {
		meta["number_of_nodes"] = int64(*c.NumberOfNodes)
	}
	if c.Encrypted != nil {
		meta["encrypted"] = *c.Encrypted
	}
	if c.PubliclyAccessible != nil {
		meta["publicly_accessible"] = *c.PubliclyAccessible
	}
	if c.EnhancedVpcRouting != nil {
		meta["enhanced_vpc_routing"] = *c.EnhancedVpcRouting
	}
	if c.ClusterCreateTime != nil {
		meta["created_at"] = c.ClusterCreateTime.UTC().Format(time.RFC3339)
	}
	if c.Endpoint != nil && str(c.Endpoint.Address) != "" {
		port := defaultPort
		if c.Endpoint.Port != nil {
			port = int(*c.Endpoint.Port)
		}
		meta["endpoint"] = str(c.Endpoint.Address)
		meta["port"] = int64(port)
		d.bind(str(c.Endpoint.Address), port)
	}
	if d.config.TagsToMetadata {
		tags := map[string]string{}
		for _, t := range c.Tags {
			tags[str(t.Key)] = str(t.Value)
		}
		for k, v := range pluginsdk.ProcessAWSTags(true, d.config.IncludeTags, tags) {
			meta[k] = v
		}
	}
	m := d.config.assetMRN(clusterType, id)
	d.addAsset(id, m, clusterType, nil, meta, nil)
	return m, nil
}

func (d *discovery) discoverWorkgroup(ctx context.Context) (string, error) {
	out, err := d.cl.serverless.GetWorkgroup(ctx, &redshiftserverless.GetWorkgroupInput{WorkgroupName: aws.String(d.config.WorkgroupName)})
	if err != nil {
		return "", fmt.Errorf("reading workgroup %s: %w", d.config.WorkgroupName, err)
	}
	w := out.Workgroup
	if w == nil {
		return "", fmt.Errorf("reading workgroup %s: AWS returned none", d.config.WorkgroupName)
	}
	name := str(w.WorkgroupName)
	meta := map[string]any{"workgroup_name": name}
	setStr(meta, "workgroup_id", w.WorkgroupId)
	setStr(meta, "namespace_name", w.NamespaceName)
	if w.BaseCapacity != nil {
		meta["base_capacity"] = int64(*w.BaseCapacity)
	}
	if w.MaxCapacity != nil {
		meta["max_capacity"] = int64(*w.MaxCapacity)
	}
	if w.PubliclyAccessible != nil {
		meta["publicly_accessible"] = *w.PubliclyAccessible
	}
	if w.EnhancedVpcRouting != nil {
		meta["enhanced_vpc_routing"] = *w.EnhancedVpcRouting
	}
	if w.CreationDate != nil {
		meta["created_at"] = w.CreationDate.UTC().Format(time.RFC3339)
	}
	if w.Endpoint != nil && str(w.Endpoint.Address) != "" {
		port := defaultPort
		if w.Endpoint.Port != nil {
			port = int(*w.Endpoint.Port)
		} else if w.Port != nil {
			port = int(*w.Port)
		}
		meta["endpoint"] = str(w.Endpoint.Address)
		meta["port"] = int64(port)
		d.bind(str(w.Endpoint.Address), port)
	}
	if ns := str(w.NamespaceName); ns != "" {
		nout, err := d.cl.serverless.GetNamespace(ctx, &redshiftserverless.GetNamespaceInput{NamespaceName: aws.String(ns)})
		if err != nil {
			return "", fmt.Errorf("reading namespace %s: %w", ns, err)
		}
		if n := nout.Namespace; n != nil {
			setStr(meta, "namespace_id", n.NamespaceId)
			setStr(meta, "db_name", n.DbName)
		}
	}
	if d.config.TagsToMetadata && str(w.WorkgroupArn) != "" {
		tout, err := d.cl.serverless.ListTagsForResource(ctx, &redshiftserverless.ListTagsForResourceInput{ResourceArn: w.WorkgroupArn})
		if err != nil {
			return "", fmt.Errorf("reading the tags of workgroup %s: %w", name, err)
		}
		tags := map[string]string{}
		for _, t := range tout.Tags {
			tags[str(t.Key)] = str(t.Value)
		}
		for k, v := range pluginsdk.ProcessAWSTags(true, d.config.IncludeTags, tags) {
			meta[k] = v
		}
	}
	m := d.config.assetMRN(workgroupType, name)
	d.addAsset(name, m, workgroupType, nil, meta, nil)
	return m, nil
}

// bind tells Marmot the endpoint belongs to this pipeline's zone, so plugins that only know a Redshift host and port, such as an ELT tool's destination, land their lineage here.
func (d *discovery) bind(address string, port int) {
	d.bindings = append(d.bindings, pluginsdk.ZoneBinding{
		Provider: provider,
		Host:     strings.ToLower(net.JoinHostPort(address, strconv.Itoa(port))),
		Zone:     d.config.Zone,
	})
}

func setStr(meta map[string]any, key string, v *string) {
	if s := str(v); s != "" {
		meta[key] = s
	}
}

func (d *discovery) addAsset(name, mrnValue, assetType string, description *string, meta map[string]any, schema map[string]string) {
	n := name
	m := mrnValue
	if len(schema) == 0 {
		schema = nil
	}
	d.assets = append(d.assets, pluginsdk.Asset{
		Name:        &n,
		MRN:         &m,
		Type:        assetType,
		Providers:   []string{provider},
		Description: description,
		Metadata:    meta,
		Schema:      schema,
		Tags:        pluginsdk.InterpolateTags(d.config.Tags, meta),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: meta,
			Priority:   1,
		}},
	})
}

func (d *discovery) addEdge(source, target, edgeType string, columns []pluginsdk.ColumnEdge) {
	key := source + "|" + target + "|" + edgeType
	if source == target || d.seenEdge[key] {
		return
	}
	d.seenEdge[key] = true
	d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType, ColumnLineage: columns})
}
