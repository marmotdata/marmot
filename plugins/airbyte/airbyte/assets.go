package airbyte

import (
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// discovery builds assets and lineage from one snapshot.
type discovery struct {
	config  *Config
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	edges   map[string]int
}

// buildDiscovery turns a snapshot into assets and lineage. Workspaces contain their sources, destinations and connections; each source feeds its connections and each connection produces into its destination; and each stream's source object feeds the connection, which produces the stream's destination object. A stream syncing selected fields also links the two objects column by column, with the connection as the job.
func buildDiscovery(config *Config, snap *snapshot) ([]pluginsdk.Asset, []pluginsdk.LineageEdge) {
	d := &discovery{config: config, edges: map[string]int{}}

	for _, w := range snap.workspaces {
		d.add(d.workspaceAsset(w))
	}
	sources := index(snap.sources)
	destinations := index(snap.destinations)
	for _, s := range snap.sources {
		d.add(d.connectorAsset(typeSource, "source_id", s))
		d.link(d.mrn(typeWorkspace, s.WorkspaceID), d.mrn(typeSource, s.ID), "CONTAINS")
	}
	for _, dst := range snap.destinations {
		d.add(d.connectorAsset(typeDestination, "destination_id", dst))
		d.link(d.mrn(typeWorkspace, dst.WorkspaceID), d.mrn(typeDestination, dst.ID), "CONTAINS")
	}
	for _, conn := range snap.connections {
		src := sources[strings.ToLower(conn.SourceID)]
		dst := destinations[strings.ToLower(conn.DestinationID)]
		pipeline := d.mrn(typePipeline, conn.ConnectionID)
		d.add(d.pipelineAsset(conn, src, dst))
		d.link(d.mrn(typeWorkspace, conn.WorkspaceID), pipeline, "CONTAINS")
		d.link(d.mrn(typeSource, src.ID), pipeline, "FEEDS")
		d.link(pipeline, d.mrn(typeDestination, dst.ID), "PRODUCES")
		d.streamLineage(conn, src, dst, pipeline)
	}
	return d.assets, d.lineage
}

// mrn builds the MRN of an asset the plugin owns. Airbyte names are not unique, so every level is the object's ID.
func (d *discovery) mrn(assetType, id string) string {
	return d.config.AssetMRN(assetType, provider, strings.ToLower(id))
}

func (d *discovery) add(a pluginsdk.Asset) {
	d.assets = append(d.assets, a)
}

// link records an edge once, however many streams find it.
func (d *discovery) link(source, target, edgeType string) {
	d.linkColumns(source, target, edgeType, "", nil)
}

// linkColumns records an edge once, merging the column lineage of every stream that finds it.
func (d *discovery) linkColumns(source, target, edgeType, job string, columns []pluginsdk.ColumnEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if i, ok := d.edges[key]; ok {
		for _, c := range columns {
			if !slices.ContainsFunc(d.lineage[i].ColumnLineage, func(e pluginsdk.ColumnEdge) bool { return e.ToColumn == c.ToColumn }) {
				d.lineage[i].ColumnLineage = append(d.lineage[i].ColumnLineage, c)
			}
		}
		return
	}
	d.edges[key] = len(d.lineage)
	d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType, JobMRN: job, ColumnLineage: columns})
}

func (d *discovery) streamLineage(conn connection, src, dst connector, pipeline string) {
	rule := namespaceRule{Definition: conn.NamespaceDefinition, Format: conn.NamespaceFormat, Prefix: conn.Prefix}
	for _, s := range conn.Configurations.Streams {
		ref := streamRef{Namespace: s.Namespace, Name: s.Name}
		from, fromOK := sourceDataset(src.Type, src.Configuration, ref)
		to, toOK := destinationDataset(dst.Type, dst.Configuration, rule, ref)
		if fromOK {
			d.link(from.MRN(), pipeline, "FEEDS")
		}
		if toOK {
			d.link(pipeline, to.MRN(), "PRODUCES")
		}
		if fromOK && toOK && from.Table && to.Table && d.config.IncludeColumnLineage {
			if columns := columnLineage(s, to); len(columns) > 0 {
				d.linkColumns(from.MRN(), to.MRN(), "DEPENDS_ON", pipeline, columns)
			}
		}
	}
}

// columnLineage links each selected top-level field to the column it lands in, after the stream's mappers: a renamed field lands under its new name, a hashed or encrypted one under its name with the mapper's suffix, and a filtered one nowhere. A stream that syncs every field gives none, since the API does not list the fields.
func columnLineage(s stream, to dataset) []pluginsdk.ColumnEdge {
	if len(s.SelectedFields) == 0 {
		return nil
	}
	var fields []string
	for _, f := range s.SelectedFields {
		if len(f.FieldPath) == 0 || f.FieldPath[0] == "" || slices.Contains(fields, f.FieldPath[0]) {
			continue
		}
		fields = append(fields, f.FieldPath[0])
	}
	landed := make(map[string]string, len(fields))
	for _, f := range fields {
		landed[f] = f
	}
	for _, m := range s.Mappers {
		cfg := configMap(m.MapperConfiguration)
		switch m.Type {
		case "field-renaming":
			if from, ok := findLanded(landed, cfg.str("originalFieldName")); ok {
				landed[from] = cfg.str("newFieldName")
			}
		case "hashing", "encryption":
			if from, ok := findLanded(landed, cfg.str("targetField")); ok {
				landed[from] += cfg.str("fieldNameSuffix")
			}
		case "field-filtering":
			if from, ok := findLanded(landed, cfg.str("targetField")); ok {
				delete(landed, from)
			}
		}
	}
	var out []pluginsdk.ColumnEdge
	for _, f := range fields {
		col, ok := landed[f]
		if !ok || col == "" {
			continue
		}
		if to.column != nil {
			col = to.column(col)
		}
		out = append(out, pluginsdk.ColumnEdge{FromColumns: []string{f}, ToColumn: col})
	}
	return out
}

// findLanded finds the source field that currently lands under a column name.
func findLanded(landed map[string]string, column string) (string, bool) {
	if column == "" {
		return "", false
	}
	for from, to := range landed {
		if to == column {
			return from, true
		}
	}
	return "", false
}

func (d *discovery) newAsset(assetType, id, name string, metadata map[string]any) pluginsdk.Asset {
	mrnValue := d.mrn(assetType, id)
	if name == "" {
		name = id
	}
	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

func (d *discovery) workspaceAsset(w workspace) pluginsdk.Asset {
	metadata := map[string]any{"workspace_id": strings.ToLower(w.WorkspaceID)}
	putIf(metadata, "data_residency", w.DataResidency)
	return d.newAsset(typeWorkspace, w.WorkspaceID, w.Name, metadata)
}

func (d *discovery) connectorAsset(assetType, idKey string, c connector) pluginsdk.Asset {
	metadata := map[string]any{idKey: strings.ToLower(c.ID), "workspace_id": strings.ToLower(c.WorkspaceID)}
	putIf(metadata, "connector_type", c.Type)
	putIf(metadata, "definition_id", strings.ToLower(c.DefinitionID))
	putIf(metadata, "created_at", createdAt(c.CreatedAt))
	return d.newAsset(assetType, c.ID, c.Name, metadata)
}

func (d *discovery) pipelineAsset(conn connection, src, dst connector) pluginsdk.Asset {
	metadata := map[string]any{
		"connection_id":  strings.ToLower(conn.ConnectionID),
		"workspace_id":   strings.ToLower(conn.WorkspaceID),
		"source_id":      strings.ToLower(conn.SourceID),
		"destination_id": strings.ToLower(conn.DestinationID),
		"stream_count":   len(conn.Configurations.Streams),
	}
	putIf(metadata, "source_type", src.Type)
	putIf(metadata, "destination_type", dst.Type)
	putIf(metadata, "status", conn.Status)
	putIf(metadata, "schedule_type", conn.Schedule.ScheduleType)
	putIf(metadata, "cron_expression", conn.Schedule.CronExpression)
	putIf(metadata, "basic_timing", conn.Schedule.BasicTiming)
	putIf(metadata, "namespace_definition", conn.NamespaceDefinition)
	putIf(metadata, "namespace_format", conn.NamespaceFormat)
	putIf(metadata, "prefix", conn.Prefix)
	putIf(metadata, "non_breaking_schema_updates_behavior", conn.NonBreakingSchemaUpdatesBehavior)
	putIf(metadata, "created_at", createdAt(conn.CreatedAt))

	if len(conn.Configurations.Streams) > 0 {
		streams := make([]StreamFields, 0, len(conn.Configurations.Streams))
		for _, s := range conn.Configurations.Streams {
			streams = append(streams, streamFields(s))
		}
		sort.SliceStable(streams, func(i, j int) bool {
			if streams[i].Namespace != streams[j].Namespace {
				return streams[i].Namespace < streams[j].Namespace
			}
			return streams[i].Name < streams[j].Name
		})
		metadata["streams"] = streams
	}
	var tags []string
	for _, t := range conn.Tags {
		if t.Name != "" && !slices.Contains(tags, t.Name) {
			tags = append(tags, t.Name)
		}
	}
	if len(tags) > 0 {
		sort.Strings(tags)
		metadata["airbyte_tags"] = tags
	}
	return d.newAsset(typePipeline, conn.ConnectionID, conn.Name, metadata)
}

func streamFields(s stream) StreamFields {
	out := StreamFields{Namespace: s.Namespace, Name: s.Name, SyncMode: s.SyncMode}
	if len(s.CursorField) > 0 {
		out.CursorField = s.CursorField
	}
	for _, pk := range s.PrimaryKey {
		if len(pk) > 0 {
			out.PrimaryKey = append(out.PrimaryKey, strings.Join(pk, "."))
		}
	}
	for _, f := range s.SelectedFields {
		if len(f.FieldPath) > 0 {
			out.SelectedFields = append(out.SelectedFields, strings.Join(f.FieldPath, "."))
		}
	}
	for _, m := range s.Mappers {
		if m.Type != "" {
			out.Mappers = append(out.Mappers, m.Type)
		}
	}
	return out
}

// createdAt formats a creation time the API gives as a Unix time. Connectors and connections give seconds and some objects milliseconds, so a value too large to be seconds is read as milliseconds.
func createdAt(v int64) string {
	if v <= 0 {
		return ""
	}
	if v > 100_000_000_000 {
		return time.UnixMilli(v).UTC().Format(time.RFC3339)
	}
	return time.Unix(v, 0).UTC().Format(time.RFC3339)
}

func putIf(metadata map[string]any, key, value string) {
	if value != "" {
		metadata[key] = value
	}
}
