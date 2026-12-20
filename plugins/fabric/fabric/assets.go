package fabric

import (
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// webBase is the Fabric portal, which workspace links point at.
const webBase = "https://app.fabric.microsoft.com"

// Every Fabric item has an ID that is unique across the tenant and survives a rename, so an item's MRN is its ID and a table's is its item's ID, its schema and its name (see tablePath). The name shown is the item's own.

type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	// items maps every catalogued item's lowercased ID to its asset type, so a shortcut or pipeline that names an item by ID alone can be linked.
	items map[string]string
	now   time.Time
}

func (b *builder) mrn(assetType string, path ...string) string {
	return b.config.AssetMRN(assetType, mrnProvider, path...)
}

func (b *builder) itemMRN(assetType, id string) string { return b.mrn(assetType, lower(id)) }

func (b *builder) tableMRN(itemID, schema, table string) string {
	return b.mrn(tableType, tablePath(itemID, schema, table)...)
}

func (b *builder) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if b.seen[key] {
		return
	}
	b.seen[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// add appends an asset and returns its index in the result.
func (b *builder) add(assetType, name, mrnValue, description, url string, metadata map[string]any) int {
	a := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: b.now,
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		d := description
		a.Description = &d
	}
	if url != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: "fabric", URL: url}}
	}
	b.result.Assets = append(b.result.Assets, a)
	return len(b.result.Assets) - 1
}

// putIf stores a string unless it is empty.
func putIf(metadata map[string]any, key, value string) {
	if value != "" {
		metadata[key] = value
	}
}

func sortedByID[T any](items []T, id func(T) string) []T {
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(a, b T) int { return strings.Compare(lower(id(a)), lower(id(b))) })
	return out
}

// build turns what a run read into assets and lineage.
func build(config *Config, snap *snapshot) (*pluginsdk.DiscoveryResult, error) {
	b := &builder{config: config, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, items: map[string]string{}, now: time.Now()}
	workspaces := sortedByID(snap.Workspaces, func(w workspaceSnapshot) string { return w.Workspace.ID })
	for _, w := range workspaces {
		for _, it := range w.Items {
			b.items[lower(it.ID)] = itemTypes[it.Type]
		}
	}
	for i := range workspaces {
		b.workspace(&workspaces[i])
	}
	return b.result, nil
}

func (b *builder) workspace(w *workspaceSnapshot) {
	ws := w.Workspace
	wsMRN := b.itemMRN(workspaceType, ws.ID)
	url := webBase + "/groups/" + lower(ws.ID)
	meta := map[string]any{"workspace_id": lower(ws.ID), "url": url}
	putIf(meta, "type", ws.Type)
	putIf(meta, "capacity_id", lower(ws.CapacityID))
	putIf(meta, "capacity_region", ws.CapacityRegion)
	b.add(workspaceType, ws.DisplayName, wsMRN, ws.Description, url, meta)

	for _, it := range sortedByID(w.Items, func(i item) string { return i.ID }) {
		b.item(w, wsMRN, it)
	}
}

func (b *builder) item(w *workspaceSnapshot, wsMRN string, it item) {
	id := lower(it.ID)
	assetType := itemTypes[it.Type]
	m := b.itemMRN(assetType, id)
	meta := map[string]any{"item_id": id, "item_type": it.Type, "workspace_id": lower(w.Workspace.ID), "workspace": w.Workspace.DisplayName}
	typed, hasTyped := w.Properties[id]
	label := it.SensitivityLabel
	if hasTyped && typed.SensitivityLabel != nil {
		label = typed.SensitivityLabel
	}
	if label != nil {
		putIf(meta, "sensitivity_label_id", lower(label.ID))
	}
	var props itemProperties
	if hasTyped && typed.Properties != nil {
		props = *typed.Properties
	}
	putIf(meta, "onelake_tables_path", props.OneLakeTablesPath)
	putIf(meta, "onelake_files_path", props.OneLakeFilesPath)
	putIf(meta, "default_schema", props.DefaultSchema)
	putIf(meta, "collation", props.CollationType)
	putIf(meta, "created_at", props.CreatedDate)
	putIf(meta, "query_service_uri", props.QueryServiceURI)
	putIf(meta, "ingestion_service_uri", props.IngestionServiceURI)
	putIf(meta, "database_type", props.DatabaseType)
	putIf(meta, "connection_string", props.ConnectionString)
	if p := props.SQLEndpointProperties; p != nil {
		putIf(meta, "sql_endpoint_id", lower(p.ID))
		putIf(meta, "connection_string", p.ConnectionString)
	}
	src, hasSource := w.Mirrors[id]
	if hasSource {
		putIf(meta, "source_type", src.Type)
		putIf(meta, "source_database", src.Database)
	}
	b.add(assetType, it.DisplayName, m, it.Description, "", meta)
	b.link(wsMRN, m, "CONTAINS")

	// A lakehouse's or mirrored database's SQL analytics endpoint reads its tables.
	if p := props.SQLEndpointProperties; p != nil && b.items[lower(p.ID)] == sqlEndpointType {
		b.link(m, b.itemMRN(sqlEndpointType, p.ID), "FEEDS")
	}
	if pid := lower(props.ParentEventhouseID); pid != "" && b.items[pid] == eventhouseType {
		b.link(b.itemMRN(eventhouseType, pid), m, "CONTAINS")
	}

	switch it.Type {
	case "Lakehouse":
		b.lakehouse(w, it, m)
	case "MirroredDatabase":
		b.mirroredTables(w, it, m, src, hasSource)
	case "DataPipeline":
		for _, inv := range w.Invokes[id] {
			b.link(m, b.itemMRN(inv.AssetType, inv.ItemID), "DEPENDS_ON")
		}
	}
}

func (b *builder) lakehouse(w *workspaceSnapshot, it item, lakeMRN string) {
	id := lower(it.ID)
	tables := sortedByID(w.Tables[id], func(t lakehouseTable) string { return t.Name })
	names := map[string]int{}
	for _, t := range tables {
		m := b.tableMRN(id, defaultSchema, t.Name)
		meta := map[string]any{"item_id": id, "item": it.DisplayName, "workspace_id": lower(w.Workspace.ID), "schema": defaultSchema}
		putIf(meta, "table_type", t.Type)
		putIf(meta, "format", t.Format)
		putIf(meta, "location", t.Location)
		a := &b.result.Assets[b.add(tableType, t.Name, m, "", "", meta)]
		parent := lakeMRN
		a.ParentMRN = &parent
		names[lower(t.Name)] = len(b.result.Assets) - 1
		b.link(lakeMRN, m, "CONTAINS")
	}

	shortcuts := slices.Clone(w.Shortcuts[id])
	slices.SortStableFunc(shortcuts, func(x, y shortcut) int {
		return strings.Compare(lower(x.Path+"/"+x.Name), lower(y.Path+"/"+y.Name))
	})
	for _, sc := range shortcuts {
		source, location := b.shortcutSource(sc)
		target := lakeMRN
		// A shortcut directly under Tables is a table of the lakehouse.
		if schema, table, ok := oneLakeTable(strings.Trim(sc.Path, "/") + "/" + sc.Name); ok && schema == defaultSchema {
			if i, found := names[lower(table)]; found {
				target = *b.result.Assets[i].MRN
				meta := b.result.Assets[i].Metadata
				putIf(meta, "shortcut_type", sc.Target.Type)
				putIf(meta, "shortcut_location", location)
			}
		}
		if source != "" {
			b.link(source, target, "FEEDS")
		}
	}
}

// shortcutSource names what a shortcut points at, and says where in words.
func (b *builder) shortcutSource(sc shortcut) (string, string) {
	t := sc.Target
	switch t.Type {
	case "OneLake":
		if t.OneLake == nil || !uuidPattern.MatchString(t.OneLake.ItemID) {
			return "", ""
		}
		location := lower(t.OneLake.WorkspaceID) + "/" + lower(t.OneLake.ItemID) + "/" + strings.Trim(t.OneLake.Path, "/")
		if schema, table, ok := oneLakeTable(t.OneLake.Path); ok {
			return b.tableMRN(t.OneLake.ItemID, schema, table), location
		}
		if assetType, ok := b.items[lower(t.OneLake.ItemID)]; ok {
			return b.itemMRN(assetType, t.OneLake.ItemID), location
		}
		return "", location
	case "AdlsGen2", "AzureBlobStorage", "AmazonS3", "GoogleCloudStorage":
		st := map[string]*storageTarget{"AdlsGen2": t.AdlsGen2, "AzureBlobStorage": t.AzureBlobStorage, "AmazonS3": t.AmazonS3, "GoogleCloudStorage": t.GoogleCloudStorage}[t.Type]
		location := ""
		if st != nil {
			location = strings.TrimRight(st.Location, "/") + "/" + strings.TrimLeft(st.Subpath, "/")
		}
		m, _ := storageMRN(t.Type, st)
		return m, strings.TrimRight(location, "/")
	}
	return "", ""
}

func (b *builder) mirroredTables(w *workspaceSnapshot, it item, dbMRN string, src mirrorSource, hasSource bool) {
	id := lower(it.ID)
	tables := slices.Clone(w.MirroredTables[id])
	slices.SortStableFunc(tables, func(x, y mirroredTable) int {
		return strings.Compare(lower(x.SourceSchemaName+"."+x.SourceTableName), lower(y.SourceSchemaName+"."+y.SourceTableName))
	})
	for _, t := range tables {
		if t.SourceTableName == "" {
			continue
		}
		schema := t.SourceSchemaName
		if schema == "" {
			schema = defaultSchema
		}
		m := b.tableMRN(id, schema, t.SourceTableName)
		if b.seen["asset|"+m] {
			continue
		}
		b.seen["asset|"+m] = true
		meta := map[string]any{"item_id": id, "item": it.DisplayName, "workspace_id": lower(w.Workspace.ID), "schema": schema, "source_table": t.SourceTableName}
		putIf(meta, "source_schema", t.SourceSchemaName)
		a := &b.result.Assets[b.add(tableType, t.SourceTableName, m, "", "", meta)]
		parent := dbMRN
		a.ParentMRN = &parent
		b.link(dbMRN, m, "CONTAINS")
		if hasSource {
			if up, ok := sourceTableMRN(src, t.SourceSchemaName, t.SourceTableName); ok {
				b.link(up, m, "FEEDS")
			}
		}
	}
}
