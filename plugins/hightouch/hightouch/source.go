// Package hightouch catalogues a Hightouch workspace: its sources, models, destinations, each sync as a Pipeline and the destination objects syncs write, with lineage from warehouse tables and dbt models through models and syncs to the objects, column by column from each sync's field mappings. It also offers tools to read a sync's status and runs, start a run, start a full resync and disable and enable a sync, and a trigger that reports failed syncs.
package hightouch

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
	provider        = "Hightouch"
	sourceType      = "Source"
	modelType       = "Model"
	destinationType = "Destination"
	pipelineType    = "Pipeline"
	objectType      = "Object"

	defaultPageSize = 100
	maxPageSize     = 1000
)

// Config for the Hightouch plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	APIKey string `json:"api_key" label:"API key" description:"A Hightouch workspace API key, from Settings, API keys." validate:"required" sensitive:"true"`

	DiscoverLineage      bool `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link warehouse tables and dbt models, models, syncs and destination objects." default:"true"`
	IncludeColumnLineage bool `json:"include_column_lineage" group:"Discovery" label:"Column lineage" description:"Link model columns to the destination fields each sync maps them to." default:"true"`

	SourceZones map[string]string `json:"source_zones,omitempty" group:"Advanced" label:"Source zones" description:"Marmot zone of each source's warehouse, as source ID, slug or name to zone. Without it, warehouses reached by host carry the host as a hint."`
	DbtZone     string            `json:"dbt_zone,omitempty" group:"Advanced" label:"dbt zone" description:"Zone of the dbt pipeline that catalogues the dbt models Hightouch models are built on."`
	PageSize    int               `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Items asked for per page when listing sources, models, destinations and syncs." default:"100" validate:"omitempty,min=1,max=1000"`

	// Tools bounds what tools may change. A runner sets it in its own config, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// Example configuration for the plugin
var _ = `
api_key: "${HIGHTOUCH_API_KEY}"
source_zones:
  snowflake-prod: snowflake-prod
tags:
  - "hightouch"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "hightouch",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Hightouch",
		Description:   "Discover sources, models, destinations and syncs from Hightouch, with lineage from warehouse tables to the objects syncs write in each destination",
		Icon:          "hightouch",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SourceFields{}, sourceType, "Hightouch source metadata fields"),
			pluginsdk.AssetSchemaOf(ModelFields{}, modelType, "Hightouch model metadata fields"),
			pluginsdk.AssetSchemaOf(DestinationFields{}, destinationType, "Hightouch destination metadata fields"),
			pluginsdk.AssetSchemaOf(SyncFields{}, pipelineType, "Hightouch sync metadata fields"),
			pluginsdk.AssetSchemaOf(ObjectFields{}, objectType, "Hightouch destination object metadata fields"),
		},
	}
}

// Source implements the Hightouch plugin.
type Source struct {
	// baseURL is the API root; empty is Hightouch's. Tests point it at a fake.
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
	if _, ok := rawConfig["discover_lineage"]; !ok {
		config.DiscoverLineage = true
	}
	if _, ok := rawConfig["include_column_lineage"]; !ok {
		config.IncludeColumnLineage = true
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if strings.TrimSpace(config.APIKey) == "" {
		return nil, fmt.Errorf("api_key is required")
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), s.baseURL, config.APIKey)
}

// Validate validates the plugin configuration without calling Hightouch.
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
}

// objectAsset gathers what every sync writing one destination object says about it, so the object is sent once.
type objectAsset struct {
	mrn      string
	name     string
	metadata map[string]any
	columns  map[string]bool
}

// Discover catalogues the workspace's sources, models, destinations and syncs. Every list is read in full before anything is sent, so a failed read fails the run rather than withdrawing assets.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.client(ctx, config)

	sources, err := c.listSources(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Hightouch sources: %w", err)
	}
	models, err := c.listModels(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Hightouch models: %w", err)
	}
	destinations, err := c.listDestinations(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Hightouch destinations: %w", err)
	}
	syncs, err := c.listSyncs(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Hightouch syncs: %w", err)
	}

	d := &discovery{
		config:  config,
		result:  &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:   map[string]bool{},
		objects: map[string]*objectAsset{},
	}
	d.build(sources, models, destinations, syncs)
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Hightouch discovery completed")
	return d.result, nil
}

func (d *discovery) build(sources []source, models []model, destinations []destination, syncs []sync) {
	sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	sort.Slice(destinations, func(i, j int) bool { return destinations[i].ID < destinations[j].ID })
	sort.Slice(syncs, func(i, j int) bool { return syncs[i].ID < syncs[j].ID })

	sourceByID := map[int64]*source{}
	for i := range sources {
		src := &sources[i]
		sourceByID[src.ID] = src
		d.addAsset(d.sourceMRN(src.ID), sourceType, src.Name, nil, sourceMetadata(src), nil)
	}

	modelByID := map[int64]*model{}
	for i := range models {
		m := &models[i]
		modelByID[m.ID] = m
		src := sourceByID[m.SourceID]
		modelMRN := d.modelMRN(m.ID)
		d.addAsset(modelMRN, modelType, m.Name, m.Description, modelMetadata(m, src), nil)
		if src != nil {
			d.link(d.sourceMRN(src.ID), modelMRN, "CONTAINS", nil)
		}
		if d.config.DiscoverLineage {
			for _, upstream := range d.modelUpstreams(m, src) {
				d.link(upstream, modelMRN, "FEEDS", nil)
			}
		}
	}

	destByID := map[int64]*destination{}
	for i := range destinations {
		dest := &destinations[i]
		destByID[dest.ID] = dest
		d.addAsset(d.destinationMRN(dest.ID), destinationType, dest.Name, nil, destinationMetadata(dest), nil)
	}

	for i := range syncs {
		d.discoverSync(&syncs[i], modelByID[syncs[i].ModelID], destByID[syncs[i].DestinationID])
	}

	// Objects go last, each once with the fields of every sync that writes it.
	keys := make([]string, 0, len(d.objects))
	for k := range d.objects {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		o := d.objects[k]
		var cols []objectColumn
		for _, name := range sortedKeys(o.columns) {
			cols = append(cols, objectColumn{Name: name, DataType: "unknown"})
		}
		d.addAsset(o.mrn, objectType, o.name, nil, o.metadata, cols)
	}
}

func (d *discovery) discoverSync(s *sync, m *model, dest *destination) {
	syncMRN := d.syncMRN(s.ID)
	object := destinationObject(s.Configuration)
	name := s.Slug
	if name == "" {
		name = id(s.ID)
	}
	d.addAsset(syncMRN, pipelineType, name, nil, syncMetadata(s, m, dest, object), nil)
	if !d.config.DiscoverLineage {
		return
	}

	modelMRN := ""
	if m != nil {
		modelMRN = d.modelMRN(m.ID)
		d.link(modelMRN, syncMRN, "FEEDS", nil)
	}
	if dest == nil {
		return
	}
	destMRN := d.destinationMRN(dest.ID)
	if object == "" {
		// A sync with no object, such as an audience sent to an ad platform, writes the destination itself.
		d.link(syncMRN, destMRN, "PRODUCES", nil)
		return
	}

	objMRN := d.config.AssetMRN(objectType, provider, id(dest.ID), object)
	o, ok := d.objects[objMRN]
	if !ok {
		o = &objectAsset{mrn: objMRN, name: object, columns: map[string]bool{}, metadata: map[string]any{
			"destination_id": id(dest.ID),
			"object":         object,
		}}
		setString(o.metadata, "destination", dest.Name)
		setString(o.metadata, "destination_type", dest.Type)
		d.objects[objMRN] = o
	}
	d.link(destMRN, objMRN, "CONTAINS", nil)
	d.link(syncMRN, objMRN, "PRODUCES", nil)

	mappings := fieldMappings(s.Configuration)
	for _, fm := range mappings {
		o.columns[fm.To] = true
	}
	if d.config.IncludeColumnLineage && modelMRN != "" && len(mappings) > 0 {
		cols := make([]pluginsdk.ColumnEdge, 0, len(mappings))
		for _, fm := range mappings {
			cols = append(cols, pluginsdk.ColumnEdge{FromColumns: []string{fm.From}, ToColumn: fm.To})
		}
		d.link(modelMRN, objMRN, "DEPENDS_ON", &pluginsdk.LineageEdge{JobMRN: syncMRN, ColumnLineage: cols})
	}
}

// modelUpstreams is what a model reads: the warehouse table of a table model, or the dbt model of a dbt model. A SQL model's tables are not parsed out of its SQL.
func (d *discovery) modelUpstreams(m *model, src *source) []string {
	switch {
	case m.Table != nil && m.Table.Name != "" && src != nil:
		if t, ok := sourceTable(src.Type, src.Configuration, m.Table.Name); ok {
			return []string{tableMRN(t, d.sourceZone(src))}
		}
		log.Debug().Str("source_type", src.Type).Msg("No Marmot plugin names tables in this source; the table model gets no upstream lineage")
	case m.Dbt != nil:
		if u := dbtModelMRN(m.Dbt, d.config.DbtZone); u != "" {
			return []string{u}
		}
	case m.DbtCloud != nil:
		// dbt Cloud models carry no database or schema, so their dbt model cannot be named.
	}
	return nil
}

func (d *discovery) sourceZone(src *source) string {
	for key, zone := range d.config.SourceZones {
		if matches(key, src.ID, src.Slug, src.Name) {
			return strings.TrimSpace(zone)
		}
	}
	return ""
}

func (d *discovery) sourceMRN(sid int64) string {
	return d.config.AssetMRN(sourceType, provider, id(sid))
}

func (d *discovery) modelMRN(mid int64) string {
	return d.config.AssetMRN(modelType, provider, id(mid))
}

func (d *discovery) destinationMRN(did int64) string {
	return d.config.AssetMRN(destinationType, provider, id(did))
}

func (d *discovery) syncMRN(sid int64) string {
	return d.config.AssetMRN(pipelineType, provider, id(sid))
}

// destinationObjectKeys may name the object, table or list a sync writes, in priority order; the configuration's shape depends on the destination.
var destinationObjectKeys = []string{"object", "tableName", "table", "destinationTable", "listName"}

// destinationObject is the object, table or event a sync writes, or "" when its configuration names none.
func destinationObject(cfg map[string]any) string {
	if cfg["type"] == "event" {
		if n := nameOf(cfg["eventName"]); n != "" {
			return n
		}
	}
	for _, key := range destinationObjectKeys {
		if n := nameOf(cfg[key]); n != "" {
			return n
		}
	}
	return ""
}

func nameOf(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case map[string]any:
		for _, k := range []string{"name", "from"} {
			if s, ok := t[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

type fieldMapping struct {
	From string
	To   string
}

// fieldMappings is each model column a sync copies and the destination field it lands in, with the field the sync matches records on first. Static values and templates copy no column, so they are left out.
func fieldMappings(cfg map[string]any) []fieldMapping {
	var out []fieldMapping
	seen := map[string]bool{}
	add := func(item map[string]any, fromKey, toKey string) {
		if t, ok := item["type"].(string); ok && t != "" && t != "standard" {
			return
		}
		from, _ := item[fromKey].(string)
		to, _ := item[toKey].(string)
		from, to = strings.TrimSpace(from), strings.TrimSpace(to)
		if from == "" || to == "" || seen[from+"\x00"+to] {
			return
		}
		seen[from+"\x00"+to] = true
		out = append(out, fieldMapping{From: from, To: to})
	}
	if ext, ok := cfg["externalIdMapping"].(map[string]any); ok {
		add(ext, "from", "to")
	}
	for _, spec := range [][3]string{{"mappings", "from", "to"}, {"fieldMappings", "sourceField", "destinationField"}} {
		items, ok := cfg[spec[0]].([]any)
		if !ok {
			continue
		}
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				add(m, spec[1], spec[2])
			}
		}
	}
	return out
}

// scheduleOf is a sync's schedule type and, for an interval or cron schedule, its interval or expression.
func scheduleOf(s *schedule) (kind, detail string) {
	if s == nil || s.Type == "" {
		return "manual", ""
	}
	switch s.Type {
	case "interval":
		if iv, ok := s.Schedule["interval"].(map[string]any); ok {
			unit, _ := iv["unit"].(string)
			if q, ok := iv["quantity"].(float64); ok && unit != "" {
				return s.Type, fmt.Sprintf("every %s %s", strconv.FormatFloat(q, 'f', -1, 64), unit)
			}
		}
	case "cron":
		if e, ok := s.Schedule["expression"].(string); ok {
			return s.Type, e
		}
	}
	return s.Type, ""
}

func sourceMetadata(src *source) map[string]any {
	m := map[string]any{"source_id": id(src.ID)}
	setString(m, "slug", src.Slug)
	setString(m, "source_type", src.Type)
	setString(m, "created_at", src.CreatedAt)
	// Only these settings are read from the configuration: the rest may hold credentials.
	setString(m, "host", firstStr(src.Configuration, "host", "hostname", "server"))
	setString(m, "account", str(src.Configuration, "account"))
	setString(m, "project", firstStr(src.Configuration, "project", "projectId", "project_id"))
	setString(m, "catalog", str(src.Configuration, "catalog"))
	setString(m, "database", str(src.Configuration, "database"))
	setString(m, "schema", str(src.Configuration, "schema"))
	return m
}

func modelMetadata(m *model, src *source) map[string]any {
	md := map[string]any{"model_id": id(m.ID), "source_id": id(m.SourceID), "is_schema": m.IsSchema}
	setString(md, "slug", m.Slug)
	setString(md, "query_type", m.QueryType)
	setString(md, "primary_key", m.PrimaryKey)
	setString(md, "created_at", m.CreatedAt)
	if src != nil {
		setString(md, "source", src.Name)
		setString(md, "source_type", src.Type)
	}
	if m.Table != nil {
		setString(md, "table_name", m.Table.Name)
	}
	if m.Raw != nil {
		setString(md, "sql", m.Raw.SQL)
	}
	for _, ref := range []*dbtRef{m.Dbt, m.DbtCloud} {
		if ref != nil {
			setString(md, "dbt_unique_id", ref.DbtUniqueID)
		}
	}
	if len(m.Tags) > 0 {
		md["hightouch_tags"] = m.Tags
	}
	return md
}

func destinationMetadata(dest *destination) map[string]any {
	m := map[string]any{"destination_id": id(dest.ID)}
	setString(m, "slug", dest.Slug)
	setString(m, "destination_type", dest.Type)
	setString(m, "created_at", dest.CreatedAt)
	return m
}

// syncMetadata leaves out status and lastRunAt, which change with every run.
func syncMetadata(s *sync, m *model, dest *destination, object string) map[string]any {
	md := map[string]any{
		"sync_id":        id(s.ID),
		"model_id":       id(s.ModelID),
		"destination_id": id(s.DestinationID),
		"disabled":       s.Disabled,
	}
	setString(md, "slug", s.Slug)
	setString(md, "created_at", s.CreatedAt)
	setString(md, "primary_key", s.PrimaryKey)
	setString(md, "object", object)
	if mode, ok := s.Configuration["mode"].(string); ok {
		setString(md, "mode", mode)
	}
	kind, detail := scheduleOf(s.Schedule)
	setString(md, "schedule_type", kind)
	setString(md, "schedule", detail)
	if m != nil {
		setString(md, "model", m.Name)
	}
	if dest != nil {
		setString(md, "destination", dest.Name)
		setString(md, "destination_type", dest.Type)
	}
	if len(s.Tags) > 0 {
		md["hightouch_tags"] = s.Tags
	}
	return md
}

// objectColumn is a field a sync writes in a destination object. Hightouch does not report the field's type.
type objectColumn struct {
	Name     string `json:"column_name"`
	DataType string `json:"data_type"`
}

func (d *discovery) addAsset(mrnValue, assetType, name string, description *string, metadata map[string]any, columns []objectColumn) {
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
		// Two syncs of one model into one object each carry their own field mappings.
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

// matches reports whether a configured name is an object's ID, or, ignoring case, its slug or name.
func matches(want string, oid int64, slug, name string) bool {
	want = strings.TrimSpace(want)
	return want == id(oid) || (slug != "" && strings.EqualFold(want, slug)) || (name != "" && strings.EqualFold(want, name))
}

func id(v int64) string { return strconv.FormatInt(v, 10) }

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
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

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
