// Package census catalogues a Census workspace through the Activations management API: its sources, datasets, segments, destinations, each sync as a Pipeline and the destination objects syncs write, with lineage from warehouse tables, datasets and segments through syncs to the objects, column by column from each sync's field mappings. It also offers tools to read a sync's status and runs, start a run, start a full sync and pause and unpause a sync, and a trigger that reports failing syncs.
package census

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider        = "Census"
	sourceType      = "Source"
	modelType       = "Model"
	segmentType     = "Segment"
	destinationType = "Destination"
	pipelineType    = "Pipeline"
	objectType      = "Object"

	defaultPageSize = 100
)

// Config for the Census plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	AccessToken string `json:"access_token" label:"Access token" description:"A Census personal access token for the Activations API, from your user settings." validate:"required" sensitive:"true"`
	Region      string `json:"region" label:"Region" description:"Region of your Census organisation: us or eu." default:"us" validate:"omitempty,oneof=us eu"`

	DiscoverLineage      bool `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link warehouse tables, datasets, segments, syncs and destination objects." default:"true"`
	IncludeColumnLineage bool `json:"include_column_lineage" group:"Discovery" label:"Column lineage" description:"Link source columns to the destination fields each sync maps them to." default:"true"`
	IncludeSegments      bool `json:"include_segments" group:"Discovery" label:"Segments" description:"Catalogue the segments of each source. Turn it off if your Census plan has no segments." default:"true"`

	SourceZones map[string]string `json:"source_zones,omitempty" group:"Advanced" label:"Source zones" description:"Marmot zone of each source's warehouse, as source ID or name to zone. Without it, warehouses reached by host carry the host as a hint."`
	PageSize    int               `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Items asked for per page when listing from Census." default:"100" validate:"omitempty,min=1,max=100"`

	// Tools bounds what tools may change. A runner sets it in its own config, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// Example configuration for the plugin
var _ = `
access_token: "${CENSUS_ACCESS_TOKEN}"
region: us
source_zones:
  warehouse: snowflake-prod
tags:
  - "census"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "census",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Census",
		Description:   "Discover sources, datasets, segments, destinations and syncs from Census, with lineage from warehouse tables to the objects syncs write in each destination",
		Icon:          "census",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SourceFields{}, sourceType, "Census source metadata fields"),
			pluginsdk.AssetSchemaOf(ModelFields{}, modelType, "Census dataset metadata fields"),
			pluginsdk.AssetSchemaOf(SegmentFields{}, segmentType, "Census segment metadata fields"),
			pluginsdk.AssetSchemaOf(DestinationFields{}, destinationType, "Census destination metadata fields"),
			pluginsdk.AssetSchemaOf(SyncFields{}, pipelineType, "Census sync metadata fields"),
			pluginsdk.AssetSchemaOf(ObjectFields{}, objectType, "Census destination object metadata fields"),
		},
	}
}

// Source implements the Census plugin.
type Source struct {
	// baseURL is the API root; empty is the configured region's. Tests point it at a fake.
	baseURL string
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	// Go's zero value for a missing bool is false, so an option documented as defaulting to true is switched on here unless the config sets it.
	for key, field := range map[string]*bool{
		"discover_lineage":       &config.DiscoverLineage,
		"include_column_lineage": &config.IncludeColumnLineage,
		"include_segments":       &config.IncludeSegments,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if config.Region == "" {
		config.Region = "us"
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if strings.TrimSpace(config.AccessToken) == "" {
		return nil, fmt.Errorf("access_token is required")
	}
	if config.Region != "us" && config.Region != "eu" {
		return nil, fmt.Errorf("region must be us or eu")
	}
	if config.PageSize < 1 || config.PageSize > maxPerPage {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPerPage)
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	base := s.baseURL
	if base == "" && config.Region == "eu" {
		base = euBaseURL
	}
	return newClient(pluginsdk.HTTPClient(ctx), base, config.AccessToken)
}

// Validate validates the plugin configuration without calling Census.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config  *Config
	result  *pluginsdk.DiscoveryResult
	edges   map[string]bool
	objects map[string]*objectAsset
	// models holds the datasets syncs name that the dataset list did not return, such as those built on dbt models, by dataset ID.
	models map[int64]*pendingAsset
}

// objectAsset gathers what every sync writing one destination object says about it, so the object is sent once.
type objectAsset struct {
	mrn      string
	name     string
	metadata map[string]any
	columns  map[string]bool
}

type pendingAsset struct {
	name        string
	description *string
	metadata    map[string]any
	columns     []assetColumn
}

// workspace is everything one discovery reads before it builds anything.
type workspace struct {
	sources     []source
	datasets    []dataset
	segments    map[int64][]segment
	activations []activation
	syncs       []sync
}

// Discover catalogues the workspace's sources, datasets, segments, destinations and syncs. Every list is read in full before anything is sent, so a failed read fails the run rather than withdrawing assets.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.client(ctx, config)
	ws := workspace{segments: map[int64][]segment{}}

	if ws.sources, err = c.listSources(ctx, config.PageSize); err != nil {
		return nil, fmt.Errorf("listing Census sources: %w", err)
	}
	if ws.datasets, err = c.listDatasets(ctx, config.PageSize); err != nil {
		return nil, fmt.Errorf("listing Census datasets: %w", err)
	}
	if config.IncludeSegments {
		for _, src := range ws.sources {
			segs, err := c.listSegments(ctx, src.ID, config.PageSize)
			if err != nil {
				return nil, fmt.Errorf("listing the segments of Census source %d (set include_segments to false to skip segments): %w", src.ID, err)
			}
			ws.segments[src.ID] = segs
		}
	}
	if ws.activations, err = c.listActivations(ctx, config.PageSize); err != nil {
		return nil, fmt.Errorf("listing Census activations: %w", err)
	}
	if ws.syncs, err = c.listSyncs(ctx, config.PageSize); err != nil {
		return nil, fmt.Errorf("listing Census syncs: %w", err)
	}

	d := &discovery{
		config:  config,
		result:  &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:   map[string]bool{},
		objects: map[string]*objectAsset{},
		models:  map[int64]*pendingAsset{},
	}
	d.build(ws)
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Census discovery completed")
	return d.result, nil
}

// index holds what syncs are resolved against.
type index struct {
	sources     map[int64]*source
	datasets    map[int64]*dataset
	segments    map[int64]*segment
	cohorts     map[int64]*segment
	activations map[string]*activation
}

func (d *discovery) build(ws workspace) {
	sort.Slice(ws.sources, func(i, j int) bool { return ws.sources[i].ID < ws.sources[j].ID })
	sort.Slice(ws.datasets, func(i, j int) bool { return ws.datasets[i].ID < ws.datasets[j].ID })
	sort.Slice(ws.activations, func(i, j int) bool { return ws.activations[i].ID < ws.activations[j].ID })
	sort.Slice(ws.syncs, func(i, j int) bool { return ws.syncs[i].ID < ws.syncs[j].ID })
	ix := index{
		sources:     map[int64]*source{},
		datasets:    map[int64]*dataset{},
		segments:    map[int64]*segment{},
		cohorts:     map[int64]*segment{},
		activations: map[string]*activation{},
	}

	for i := range ws.sources {
		src := &ws.sources[i]
		ix.sources[src.ID] = src
		d.addAsset(d.sourceMRN(src.ID), sourceType, orID(src.Name, src.ID), nil, sourceMetadata(src), nil)
	}

	for i := range ws.datasets {
		ds := &ws.datasets[i]
		ix.datasets[ds.ID] = ds
		src := ix.sources[ds.SourceID]
		modelMRN := d.modelMRN(ds.ID)
		d.addAsset(modelMRN, modelType, orID(ds.Name, ds.ID), ds.Description, datasetMetadata(ds, src), columnsOf(ds.Columns))
		if src != nil {
			d.link(d.sourceMRN(src.ID), modelMRN, "CONTAINS", nil)
		}
	}

	for _, src := range ws.sources {
		segs := ws.segments[src.ID]
		sort.Slice(segs, func(i, j int) bool { return segs[i].ID < segs[j].ID })
		for i := range segs {
			seg := &segs[i]
			ix.segments[seg.ID] = seg
			for _, co := range seg.Cohorts {
				ix.cohorts[co.ID] = seg
			}
			segMRN := d.segmentMRN(seg.ID)
			d.addAsset(segMRN, segmentType, orID(seg.Name, seg.ID), nil, segmentMetadata(seg, ix.sources[src.ID]), nil)
			d.link(d.sourceMRN(src.ID), segMRN, "CONTAINS", nil)
			if d.config.DiscoverLineage && seg.DatasetID != nil {
				if _, ok := ix.datasets[*seg.DatasetID]; ok {
					d.link(d.modelMRN(*seg.DatasetID), segMRN, "FEEDS", nil)
				}
			}
		}
	}

	for i := range ws.activations {
		act := &ws.activations[i]
		ix.activations[act.ID] = act
		d.addAsset(d.destinationMRN(act.ID), destinationType, orString(act.Name, act.ID), nil, destinationMetadata(act), nil)
	}

	for i := range ws.syncs {
		d.discoverSync(&ws.syncs[i], ix)
	}

	// Datasets only syncs name go after the syncs, each once.
	ids := make([]int64, 0, len(d.models))
	for id := range d.models {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		m := d.models[id]
		d.addAsset(d.modelMRN(id), modelType, m.name, m.description, m.metadata, m.columns)
	}

	// Objects go last, each once with the fields of every sync that writes it.
	for _, k := range sortedKeys(d.objects) {
		o := d.objects[k]
		var cols []assetColumn
		for _, name := range sortedKeys(o.columns) {
			cols = append(cols, assetColumn{Name: name, DataType: "unknown"})
		}
		d.addAsset(o.mrn, objectType, o.name, nil, o.metadata, cols)
	}
}

// syncSource is what a sync reads, as resolved against the workspace.
type syncSource struct {
	kind      string
	upstream  string
	table     string
	datasetID string
	segmentID string
}

func (d *discovery) discoverSync(s *sync, ix index) {
	syncMRN := d.syncMRN(s.ID)
	act := ix.activations[s.ActivationID]
	var src *source
	if act != nil && act.Source != nil {
		src = ix.sources[act.Source.ID]
	}
	from := d.resolveSource(s, src, ix)
	object := strings.TrimSpace(s.DestinationAttributes.Object)
	d.addAsset(syncMRN, pipelineType, orString(s.Label, id(s.ID)), nil, syncMetadata(s, act, from, object), nil)
	if !d.config.DiscoverLineage {
		return
	}

	if from.upstream != "" {
		d.link(from.upstream, syncMRN, "FEEDS", nil)
	}
	if act == nil {
		return
	}
	destMRN := d.destinationMRN(act.ID)
	if object == "" {
		// A sync that names no object writes the destination itself.
		d.link(syncMRN, destMRN, "PRODUCES", nil)
		return
	}

	objMRN := d.config.AssetMRN(objectType, provider, act.ID, object)
	o, ok := d.objects[objMRN]
	if !ok {
		o = &objectAsset{mrn: objMRN, name: object, columns: map[string]bool{}, metadata: map[string]any{
			"activation_id": act.ID,
			"object":        object,
		}}
		setString(o.metadata, "destination", act.Name)
		if act.Destination != nil {
			setString(o.metadata, "destination_type", act.Destination.Type)
		}
		d.objects[objMRN] = o
	}
	d.link(destMRN, objMRN, "CONTAINS", nil)
	d.link(syncMRN, objMRN, "PRODUCES", nil)

	mappings := fieldMappings(s.Mappings)
	for _, fm := range mappings {
		o.columns[fm.To] = true
	}
	if d.config.IncludeColumnLineage && from.upstream != "" && len(mappings) > 0 {
		cols := make([]pluginsdk.ColumnEdge, 0, len(mappings))
		for _, fm := range mappings {
			cols = append(cols, pluginsdk.ColumnEdge{FromColumns: []string{fm.From}, ToColumn: fm.To})
		}
		d.link(from.upstream, objMRN, "DEPENDS_ON", &pluginsdk.LineageEdge{JobMRN: syncMRN, ColumnLineage: cols})
	}
}

// resolveSource names what a sync reads: a warehouse table, a dataset or a segment. A dataset only a sync names, such as one built on a dbt model, is catalogued from what the sync says about it.
func (d *discovery) resolveSource(s *sync, src *source, ix index) syncSource {
	obj := s.SourceAttributes.Object
	switch kind, _ := obj["type"].(string); kind {
	case "table":
		ref := tableRef{Catalog: strOf(obj["table_catalog"]), Schema: strOf(obj["table_schema"]), Name: strOf(obj["table_name"])}
		out := syncSource{kind: "table", table: joinNonEmpty(ref.Catalog, ref.Schema, ref.Name)}
		if src == nil {
			return out
		}
		if t, ok := sourceTable(src.Type, src.ConnectionDetails, ref); ok {
			out.upstream = tableMRN(t, d.sourceZone(src))
		} else {
			log.Debug().Str("source_type", src.Type).Msg("No Marmot plugin names tables in this source; the table sync gets no upstream lineage")
		}
		return out

	case "business_object_source", "dataset":
		dsID, ok := intOf(obj["dataset_id"])
		if !ok {
			dsID, ok = intOf(obj["id"])
		}
		out := syncSource{kind: "dataset"}
		if ok {
			out.datasetID = id(dsID)
			out.upstream = d.modelMRN(dsID)
			d.noteDataset(obj, dsID, src, ix, false)
		}
		return out

	case "model":
		out := syncSource{kind: "model"}
		dsID, ok := intOf(obj["dataset_id"])
		if !ok {
			// A model that no dataset stands for has nothing in the catalog to name.
			return out
		}
		out.datasetID = id(dsID)
		out.upstream = d.modelMRN(dsID)
		d.noteDataset(obj, dsID, src, ix, true)
		return out

	case "filter_segment_source":
		out := syncSource{kind: "segment"}
		if segID, ok := intOf(obj["filter_segment_id"]); ok {
			out.segmentID = id(segID)
			if _, known := ix.segments[segID]; known {
				out.upstream = d.segmentMRN(segID)
			}
		}
		return out

	case "cohort_source":
		out := syncSource{kind: "cohort"}
		if coID, ok := intOf(obj["cohort_id"]); ok {
			if seg, known := ix.cohorts[coID]; known {
				out.segmentID = id(seg.ID)
				out.upstream = d.segmentMRN(seg.ID)
			}
		}
		return out

	case "topic":
		return syncSource{kind: "topic"}
	}
	return syncSource{}
}

// noteDataset keeps a dataset a sync names that the dataset list did not return, so it is catalogued from what the sync says about it.
func (d *discovery) noteDataset(obj map[string]any, dsID int64, src *source, ix index, fromModel bool) {
	if _, known := ix.datasets[dsID]; known {
		return
	}
	if _, pending := d.models[dsID]; !pending {
		d.models[dsID] = inlineModel(obj, dsID, src, fromModel)
		if src != nil {
			d.link(d.sourceMRN(src.ID), d.modelMRN(dsID), "CONTAINS", nil)
		}
	}
}

// inlineModel is a dataset as a sync describes it: from a Census model, whose own ID is the object's id, or from the dataset itself.
func inlineModel(obj map[string]any, dsID int64, src *source, fromModel bool) *pendingAsset {
	md := map[string]any{"dataset_id": id(dsID), "query_type": "sql"}
	if fromModel {
		md["query_type"] = "model"
		if mid, ok := intOf(obj["id"]); ok {
			md["model_id"] = id(mid)
		}
	}
	setString(md, "sql", strOf(obj["query"]))
	if compiled := strOf(obj["compiled_query"]); compiled != "" {
		md["query_type"] = "dbt"
		md["compiled_sql"] = compiled
	}
	setString(md, "created_at", strOf(obj["created_at"]))
	if src != nil {
		md["source_id"] = id(src.ID)
		setString(md, "source", src.Name)
		setString(md, "source_type", src.Type)
	}
	var cols []assetColumn
	if raw, ok := obj["columns"].([]any); ok {
		for _, c := range raw {
			if m, ok := c.(map[string]any); ok {
				if name := strOf(m["name"]); name != "" {
					cols = append(cols, assetColumn{Name: name, DataType: orString(strOf(m["type"]), "unknown")})
				}
			}
		}
	}
	p := &pendingAsset{name: orString(strOf(obj["name"]), id(dsID)), metadata: md, columns: cols}
	if desc := strOf(obj["description"]); desc != "" {
		p.description = &desc
	}
	return p
}

func (d *discovery) sourceZone(src *source) string {
	for key, zone := range d.config.SourceZones {
		key = strings.TrimSpace(key)
		if key == id(src.ID) || (src.Name != "" && strings.EqualFold(key, src.Name)) {
			return strings.TrimSpace(zone)
		}
	}
	return ""
}

func (d *discovery) sourceMRN(sid int64) string {
	return d.config.AssetMRN(sourceType, provider, id(sid))
}

func (d *discovery) modelMRN(did int64) string {
	return d.config.AssetMRN(modelType, provider, id(did))
}

func (d *discovery) segmentMRN(sid int64) string {
	return d.config.AssetMRN(segmentType, provider, id(sid))
}

func (d *discovery) destinationMRN(activationID string) string {
	return d.config.AssetMRN(destinationType, provider, activationID)
}

func (d *discovery) syncMRN(sid int64) string {
	return d.config.AssetMRN(pipelineType, provider, id(sid))
}

type fieldMapping struct {
	From string
	To   string
}

// fieldMappings is each source column a sync copies and the destination field it lands in, with the field the sync matches records on first. Constants and Liquid templates copy no column, so they are left out.
func fieldMappings(ms []mapping) []fieldMapping {
	var primary, rest []fieldMapping
	seen := map[string]bool{}
	for _, m := range ms {
		from := mappedColumn(m)
		to := strings.TrimSpace(m.To)
		if from == "" || to == "" || seen[from+"\x00"+to] {
			continue
		}
		seen[from+"\x00"+to] = true
		if m.IsPrimaryIdentifier {
			primary = append(primary, fieldMapping{From: from, To: to})
		} else {
			rest = append(rest, fieldMapping{From: from, To: to})
		}
	}
	return append(primary, rest...)
}

// mappedColumn is the source column a mapping copies, or "" for a constant or template.
func mappedColumn(m mapping) string {
	if m.From.Type != "column" {
		return ""
	}
	var col string
	if err := json.Unmarshal(m.From.Data, &col); err != nil {
		return ""
	}
	return strings.TrimSpace(col)
}

// scheduleOf is what starts a sync and, for a schedule, when.
func scheduleOf(m *syncMode) (kind, detail string) {
	if m == nil || m.Triggers == nil {
		return "manual", ""
	}
	t := m.Triggers
	if sc := t.Schedule; sc != nil && sc.Frequency != "" && sc.Frequency != "never" {
		hm := ""
		if sc.Hour != nil && sc.Minute != nil {
			hm = fmt.Sprintf("%02d:%02d", *sc.Hour, *sc.Minute)
		}
		switch sc.Frequency {
		case "expression":
			return sc.Frequency, sc.CronExpression
		case "hourly":
			if sc.Minute != nil {
				return sc.Frequency, fmt.Sprintf("at minute %d", *sc.Minute)
			}
		case "daily":
			if hm != "" {
				return sc.Frequency, "at " + hm
			}
		case "weekly":
			if hm != "" && sc.Day != "" {
				return sc.Frequency, sc.Day + " at " + hm
			}
		}
		return sc.Frequency, ""
	}
	switch {
	case t.DbtCloud != nil:
		return "dbt_cloud", "after dbt Cloud job " + t.DbtCloud.JobID
	case t.Fivetran != nil:
		return "fivetran", "after Fivetran job " + orString(t.Fivetran.JobName, t.Fivetran.JobID)
	case t.SyncSequence != nil:
		return "sync_sequence", "after sync " + id(t.SyncSequence.SyncID)
	}
	return "manual", ""
}

func sourceMetadata(src *source) map[string]any {
	m := map[string]any{"source_id": id(src.ID)}
	setString(m, "source_type", src.Type)
	setString(m, "created_at", src.CreatedAt)
	// Only these settings are read from the connection details: the rest may hold credentials.
	setString(m, "host", firstStr(src.ConnectionDetails, hostKeys...))
	setString(m, "account", str(src.ConnectionDetails, "account"))
	setString(m, "project", firstStr(src.ConnectionDetails, "project_id", "project"))
	setString(m, "catalog", str(src.ConnectionDetails, "catalog"))
	setString(m, "database", str(src.ConnectionDetails, "database"))
	return m
}

func datasetMetadata(ds *dataset, src *source) map[string]any {
	md := map[string]any{"dataset_id": id(ds.ID), "source_id": id(ds.SourceID)}
	setString(md, "resource_identifier", ds.ResourceIdentifier)
	setString(md, "query_type", orString(ds.Type, "sql"))
	setString(md, "sql", ds.Query)
	setString(md, "created_at", ds.CreatedAt)
	if src != nil {
		setString(md, "source", src.Name)
		setString(md, "source_type", src.Type)
	}
	return md
}

// segmentMetadata leaves out the record count, which changes with every refresh.
func segmentMetadata(seg *segment, src *source) map[string]any {
	md := map[string]any{"segment_id": id(seg.ID)}
	setString(md, "resource_identifier", seg.ResourceIdentifier)
	if seg.DatasetID != nil {
		md["dataset_id"] = id(*seg.DatasetID)
	}
	setString(md, "sql", seg.Query)
	setString(md, "created_at", seg.CreatedAt)
	if src != nil {
		md["source_id"] = id(src.ID)
		setString(md, "source", src.Name)
	}
	var cohorts []string
	for _, co := range seg.Cohorts {
		if co.Name != "" {
			cohorts = append(cohorts, co.Name)
		}
	}
	if len(cohorts) > 0 {
		sort.Strings(cohorts)
		md["cohorts"] = cohorts
	}
	return md
}

func destinationMetadata(act *activation) map[string]any {
	m := map[string]any{"activation_id": act.ID}
	setString(m, "group_id", act.GroupID)
	if act.Destination != nil {
		m["destination_id"] = id(act.Destination.ID)
		setString(m, "destination_type", act.Destination.Type)
		setString(m, "created_at", act.Destination.CreatedAt)
	}
	if act.Source != nil {
		m["source_id"] = id(act.Source.ID)
		setString(m, "source", act.Source.Name)
	}
	return m
}

// syncMetadata leaves out status, which changes with every run.
func syncMetadata(s *sync, act *activation, from syncSource, object string) map[string]any {
	md := map[string]any{"sync_id": id(s.ID), "paused": s.Paused}
	setString(md, "activation_id", s.ActivationID)
	setString(md, "created_at", s.CreatedAt)
	setString(md, "operation", s.Operation)
	setString(md, "object", object)
	setString(md, "source_kind", from.kind)
	setString(md, "table", from.table)
	setString(md, "dataset_id", from.datasetID)
	setString(md, "segment_id", from.segmentID)
	if s.Mode != nil {
		setString(md, "run_mode", s.Mode.Type)
	}
	kind, detail := scheduleOf(s.Mode)
	setString(md, "schedule_type", kind)
	setString(md, "schedule", detail)
	for _, m := range s.Mappings {
		if m.IsPrimaryIdentifier {
			setString(md, "primary_key", mappedColumn(m))
			break
		}
	}
	if act != nil {
		setString(md, "destination", act.Name)
		if act.Destination != nil {
			setString(md, "destination_type", act.Destination.Type)
		}
	}
	return md
}

// assetColumn is a column of a dataset, or a field a sync writes in a destination object, whose type Census does not report.
type assetColumn struct {
	Name     string `json:"column_name"`
	DataType string `json:"data_type"`
}

func columnsOf(cols []column) []assetColumn {
	out := make([]assetColumn, 0, len(cols))
	for _, c := range cols {
		if strings.TrimSpace(c.Name) != "" {
			out = append(out, assetColumn{Name: c.Name, DataType: orString(c.dataType(), "unknown")})
		}
	}
	return out
}

func (d *discovery) addAsset(mrnValue, assetType, name string, description *string, metadata map[string]any, columns []assetColumn) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      d.config.Tags,
	}
	if description != nil && strings.TrimSpace(*description) != "" {
		desc := strings.TrimSpace(*description)
		asset.Description = &desc
	}
	if len(columns) > 0 {
		if err := pluginsdk.SetColumns(&asset, columns); err != nil {
			// Only strings go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

// link records an edge once, however many objects lead to it.
func (d *discovery) link(source, target, edgeType string, extra *pluginsdk.LineageEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if extra != nil {
		// Two syncs from one source into one object each carry their own field mappings.
		key += "|" + extra.JobMRN
	}
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	edge := pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType}
	if extra != nil {
		edge.JobMRN = extra.JobMRN
		edge.ColumnLineage = extra.ColumnLineage
	}
	d.result.Lineage = append(d.result.Lineage, edge)
}

func id(v int64) string { return strconv.FormatInt(v, 10) }

func orID(name string, v int64) string { return orString(strings.TrimSpace(name), id(v)) }

func orString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// intOf reads an ID that JSON decoded as a number.
func intOf(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n > 0 && n == float64(int64(n)) {
			return int64(n), true
		}
	case string:
		if i, err := strconv.ParseInt(n, 10, 64); err == nil && i > 0 {
			return i, true
		}
	}
	return 0, false
}

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ".")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
