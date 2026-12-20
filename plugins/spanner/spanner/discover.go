package spanner

import (
	"context"
	"fmt"
	"sort"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// adminTimeout bounds one admin API listing.
const adminTimeout = time.Minute

// discovery collects one run's assets and edges.
type discovery struct {
	config *Config
	b      backend
	assets []pluginsdk.Asset
	edges  map[string]pluginsdk.LineageEdge
}

func newDiscovery(config *Config, b backend) *discovery {
	return &discovery{config: config, b: b, edges: map[string]pluginsdk.LineageEdge{}}
}

func (d *discovery) result() *pluginsdk.DiscoveryResult {
	keys := sortedKeys(d.edges)
	lineage := make([]pluginsdk.LineageEdge, 0, len(keys))
	for _, k := range keys {
		lineage = append(lineage, d.edges[k])
	}
	return &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: lineage}
}

func (d *discovery) link(source, target, kind string) {
	if source == target {
		return
	}
	d.edges[source+"\x00"+target+"\x00"+kind] = pluginsdk.LineageEdge{Source: source, Target: target, Type: kind}
}

// run reads every instance and database in scope. A configured instance or database that cannot be found, or any catalog read that fails, fails the run: sending what was read would withdraw what was not.
func (d *discovery) run(ctx context.Context) error {
	// Google's clients retry an unreachable endpoint, so each admin listing gets its own bound and an unreachable Spanner fails the run quickly.
	listCtx, cancel := context.WithTimeout(ctx, adminTimeout)
	instances, err := d.b.Instances(listCtx)
	cancel()
	if err != nil {
		return err
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].ID < instances[j].ID })
	seen := map[string]bool{}
	for _, in := range instances {
		if !d.config.wantInstance(in.ID) {
			continue
		}
		seen[in.ID] = true
		if err := d.instance(ctx, in); err != nil {
			return err
		}
	}
	for _, id := range d.config.Instances {
		if !seen[id] {
			return fmt.Errorf("instance %s was not found in project %s, or the credentials cannot see it", id, d.config.ProjectID)
		}
	}
	log.Info().Int("assets", len(d.assets)).Int("lineage", len(d.edges)).Msg("Spanner discovery completed")
	return nil
}

func (d *discovery) instance(ctx context.Context, in instanceInfo) error {
	m := map[string]any{"project_id": d.config.ProjectID, "instance_id": in.ID, "emulator": d.config.EmulatorHost != ""}
	set(m, "display_name", in.DisplayName)
	set(m, "instance_config", in.Config)
	set(m, "state", in.State)
	set(m, "edition", in.Edition)
	if len(in.Labels) > 0 {
		m["labels"] = in.Labels
	}
	// An autoscaled instance changes size by itself, so it is described by its limits rather than its current size.
	if in.Autoscaling {
		setInt(m, "autoscaling_min_nodes", in.MinNodes)
		setInt(m, "autoscaling_max_nodes", in.MaxNodes)
		setInt(m, "autoscaling_min_processing_units", in.MinProcessing)
		setInt(m, "autoscaling_max_processing_units", in.MaxProcessing)
	} else {
		setInt(m, "node_count", in.NodeCount)
		setInt(m, "processing_units", in.ProcessingUnits)
	}
	var links []pluginsdk.AssetExternalLink
	if d.config.EmulatorHost == "" {
		links = append(links, pluginsdk.AssetExternalLink{Name: "Open in Google Cloud Console",
			URL: fmt.Sprintf("https://console.cloud.google.com/spanner/instances/%s/details/databases?project=%s", in.ID, d.config.ProjectID)})
	}
	instanceMRN := d.add(typeInstance, in.ID, d.config.assetMRN(typeInstance, in.ID), m, links)

	listCtx, cancel := context.WithTimeout(ctx, adminTimeout)
	databases, err := d.b.Databases(listCtx, in.ID)
	cancel()
	if err != nil {
		return err
	}
	sort.Slice(databases, func(i, j int) bool { return databases[i].ID < databases[j].ID })
	for _, db := range databases {
		if !d.config.wantDatabase(db.ID) {
			continue
		}
		if err := d.database(ctx, in.ID, instanceMRN, db); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) database(ctx context.Context, instanceID, instanceMRN string, db databaseInfo) error {
	schema, err := readSchema(ctx, d.b, d.config, instanceID, db.ID, db.Dialect)
	if err != nil {
		return err
	}

	m := d.base(instanceID, db.ID)
	m["dialect"] = db.Dialect
	set(m, "state", db.State)
	retention := schema.options["version_retention_period"]
	if retention == "" {
		retention = db.VersionRetention
	}
	set(m, "version_retention_period", retention)
	set(m, "default_leader", firstNonEmpty(schema.options["default_leader"], db.DefaultLeader))
	m["drop_protection"] = db.DropProtection
	if !db.CreateTime.IsZero() {
		m["create_time"] = db.CreateTime.Format(time.RFC3339)
	}
	// The emulator stores nothing at rest, so it has no encryption to report.
	if d.config.EmulatorHost == "" {
		if len(db.KMSKeyNames) > 0 {
			m["encryption"] = "CUSTOMER_MANAGED_ENCRYPTION"
			m["kms_key_names"] = db.KMSKeyNames
		} else {
			m["encryption"] = "GOOGLE_DEFAULT_ENCRYPTION"
		}
	}
	var links []pluginsdk.AssetExternalLink
	if d.config.EmulatorHost == "" {
		links = append(links, pluginsdk.AssetExternalLink{Name: "Open in Google Cloud Console",
			URL: fmt.Sprintf("https://console.cloud.google.com/spanner/instances/%s/databases/%s/details/tables?project=%s", instanceID, db.ID, d.config.ProjectID)})
	}
	dbMRN := d.add(typeDatabase, db.ID, d.config.assetMRN(typeDatabase, instanceID, db.ID), m, links)
	d.link(instanceMRN, dbMRN, "CONTAINS")

	tableMRN := map[string]string{}
	for _, t := range schema.tables {
		kind := typeTable
		if t.view {
			kind = typeView
		}
		tableMRN[qualified(t.schema, t.name)] = d.config.objectMRN(kind, instanceID, db.ID, t.schema, t.name)
	}

	for _, t := range schema.tables {
		mrnValue := tableMRN[qualified(t.schema, t.name)]
		d.table(instanceID, db, t, mrnValue)
		d.link(dbMRN, mrnValue, "CONTAINS")
		// An interleaved table's rows live inside its parent's, so it depends on the parent.
		if parent, ok := tableMRN[t.parent]; ok && t.parent != "" {
			d.link(parent, mrnValue, "DEPENDS_ON")
		}
		if d.config.IncludeForeignKeyEdge {
			for _, fk := range t.foreignKeys {
				if target, ok := tableMRN[fk.ReferencedTable]; ok {
					d.link(mrnValue, target, "FOREIGN_KEY")
				}
			}
		}
	}

	for _, cs := range schema.changeStreams {
		mrnValue := d.changeStream(instanceID, db, cs)
		d.link(dbMRN, mrnValue, "CONTAINS")
		var sources []string
		if cs.all {
			for _, t := range schema.tables {
				if !t.view {
					sources = append(sources, qualified(t.schema, t.name))
				}
			}
		}
		for _, wt := range cs.tables {
			sources = append(sources, qualified(wt.schema, wt.name))
		}
		for _, name := range sources {
			if source, ok := tableMRN[name]; ok {
				d.link(source, mrnValue, "FEEDS")
			}
		}
	}

	for _, seq := range schema.sequences {
		m := d.base(instanceID, db.ID)
		set(m, "schema", seq.schema)
		m["sequence_name"] = seq.name
		m["dialect"] = db.Dialect
		set(m, "data_type", seq.dataType)
		if len(seq.options) > 0 {
			m["options"] = seq.options
		}
		mrnValue := d.add(typeSequence, seq.name, d.config.objectMRN(typeSequence, instanceID, db.ID, seq.schema, seq.name), m, nil)
		d.link(dbMRN, mrnValue, "CONTAINS")
	}
	return nil
}

// column is one column of a table asset's schema.
type column struct {
	pluginsdk.Column
	GenerationExpression string `json:"generation_expression,omitempty"`
}

func (d *discovery) table(instanceID string, db databaseInfo, t *table, mrnValue string) {
	m := d.base(instanceID, db.ID)
	set(m, "schema", t.schema)
	m["table_name"] = t.name
	m["dialect"] = db.Dialect
	kind := typeTable
	if t.view {
		kind = typeView
		set(m, "security_type", t.securityType)
	} else {
		if len(t.primaryKey) > 0 {
			m["primary_key"] = t.primaryKey
		}
		if t.parent != "" {
			m["parent_table"] = t.parent
			set(m, "interleave_type", t.interleaveType)
			set(m, "on_delete", t.onDelete)
		}
		set(m, "row_deletion_policy", t.rowDeletion)
		if len(t.indexes) > 0 {
			m["indexes"] = t.indexes
		}
		if len(t.foreignKeys) > 0 {
			m["foreign_keys"] = t.foreignKeys
		}
	}

	pk := map[string]bool{}
	for _, c := range t.primaryKey {
		pk[c] = true
	}
	fk := map[string]bool{}
	for _, k := range t.foreignKeys {
		for _, c := range k.Columns {
			fk[c] = true
		}
	}
	columns := make([]column, 0, len(t.columns))
	for _, c := range t.columns {
		col := column{Column: pluginsdk.Column{
			Name: c.name, DataType: c.dataType, Nullable: c.nullable,
			PrimaryKey: pk[c.name], ForeignKey: fk[c.name],
		}, GenerationExpression: c.generation}
		if c.defaultValue != "" {
			col.Default = c.defaultValue
		}
		columns = append(columns, col)
	}

	d.add(kind, t.name, mrnValue, m, nil)
	a := &d.assets[len(d.assets)-1]
	if t.view && t.definition != "" {
		def, lang := t.definition, "sql"
		a.Query, a.QueryLanguage = &def, &lang
	}
	if err := pluginsdk.SetColumns(a, columns); err != nil {
		log.Warn().Err(err).Str("table", t.name).Msg("Failed to set columns")
	}
}

func (d *discovery) changeStream(instanceID string, db databaseInfo, cs *changeStream) string {
	m := d.base(instanceID, db.ID)
	set(m, "schema", cs.schema)
	m["change_stream_name"] = cs.name
	m["dialect"] = db.Dialect
	m["all_tables"] = cs.all
	if len(cs.tables) > 0 {
		var tables []string
		columns := map[string][]string{}
		for _, wt := range cs.tables {
			name := qualified(wt.schema, wt.name)
			tables = append(tables, name)
			if !wt.allColumns {
				columns[name] = append([]string{}, wt.columns...)
			}
		}
		m["watched_tables"] = tables
		if len(columns) > 0 {
			m["watched_columns"] = columns
		}
	}
	if len(cs.options) > 0 {
		m["options"] = cs.options
	}
	return d.add(typeChangeStream, cs.name, d.config.objectMRN(typeChangeStream, instanceID, db.ID, cs.schema, cs.name), m, nil)
}

func (d *discovery) base(instanceID, databaseID string) map[string]any {
	return map[string]any{"project_id": d.config.ProjectID, "instance_id": instanceID, "database_id": databaseID}
}

func (d *discovery) add(kind, name, mrnValue string, metadata map[string]any, links []pluginsdk.AssetExternalLink) string {
	n, id := name, mrnValue
	d.assets = append(d.assets, pluginsdk.Asset{
		Name:          &n,
		MRN:           &id,
		Type:          kind,
		Providers:     []string{provider},
		Metadata:      metadata,
		Tags:          pluginsdk.InterpolateTags(d.config.Tags, metadata),
		ExternalLinks: links,
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	})
	return mrnValue
}

func set(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func setInt(m map[string]any, key string, value int32) {
	if value > 0 {
		m[key] = int(value)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
