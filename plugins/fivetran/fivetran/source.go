// Package fivetran catalogues a Fivetran account: each destination, each connection as a Pipeline and the tables connections write, with lineage from source tables through the connection to destination tables, column by column where the schema config gives the columns. It also offers tools to read a connection's status and sync history, start a sync, pause and resume a connection and re-sync a table, and a trigger that reports failed syncs.
package fivetran

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider        = "Fivetran"
	destinationType = "Destination"
	pipelineType    = "Pipeline"
	tableType       = "Table"

	defaultPageSize = 100
	maxPageSize     = 1000
)

// Config for the Fivetran plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	APIKey    string `json:"api_key" label:"API key" description:"A Fivetran API key, from your user or a service account under API key settings." validate:"required" sensitive:"true"`
	APISecret string `json:"api_secret" label:"API secret" description:"The secret shown with the API key when it was created." validate:"required" sensitive:"true"`

	Destinations []string `json:"destinations,omitempty" group:"Discovery" label:"Destinations" description:"Only catalog these destinations, by name or ID. Leave empty for every destination the key can see."`

	IncludeDestinationTables bool `json:"include_destination_tables" group:"Discovery" label:"Destination tables" description:"Catalog the tables each connection writes, with the columns Fivetran syncs. The warehouse's own plugin wins where both describe a table." default:"true"`
	IncludeColumns           bool `json:"include_columns" group:"Discovery" label:"Columns" description:"Read the columns of each synced table, for column schemas and column lineage. This costs one request per table." default:"true"`
	DiscoverLineage          bool `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link source tables, connections and destination tables." default:"true"`

	DestinationMap map[string]string            `json:"destination_map,omitempty" group:"Advanced" label:"Destination zones" description:"Marmot zone of each destination's warehouse, as destination name or ID to zone. Without it, warehouses reached by host carry the host as a hint."`
	ConnectionMap  map[string]map[string]string `json:"connection_map,omitempty" group:"Advanced" label:"Connection zones" description:"Marmot zone of the systems a connection reads or writes, as connection schema or ID to provider to zone, for example orders_db: {PostgreSQL: prod-eu}. An entry here wins over the destination zones."`
	PageSize       int                          `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Items asked for per page when listing groups and connections." default:"100" validate:"omitempty,min=1,max=1000"`
}

// Example configuration for the plugin
var _ = `
api_key: "${FIVETRAN_API_KEY}"
api_secret: "${FIVETRAN_API_SECRET}"
destinations:
  - "warehouse"
tags:
  - "fivetran"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "fivetran",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		// Destination tables belong to the warehouse: its own plugin's description, schema and metadata win.
		Federates:   true,
		Name:        "Fivetran",
		Description: "Discover destinations, connections and the tables they sync from Fivetran, with lineage from source to warehouse",
		Icon:        "fivetran",
		Category:    "orchestration",
		Status:      "experimental",
		Features:    []string{"Assets", "Lineage"},
		ConfigSpec:  pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(DestinationFields{}, destinationType, "Fivetran destination metadata fields"),
			pluginsdk.AssetSchemaOf(ConnectionFields{}, pipelineType, "Fivetran connection metadata fields"),
			pluginsdk.AssetSchemaOf(DestinationTableFields{}, tableType, "Fivetran destination table metadata fields"),
		},
	}
}

// Source implements the Fivetran plugin.
type Source struct {
	// baseURL is the API root; empty is Fivetran's. Tests point it at a fake.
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
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	return config, nil
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), s.baseURL, config.APIKey, config.APISecret)
}

// Validate validates the plugin configuration without calling Fivetran.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
}

// Discover catalogues the account's destinations, connections and the tables they write.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.client(ctx, config)
	d := &discovery{config: config, result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}, edges: map[string]bool{}}

	groups, err := c.listGroups(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Fivetran destinations: %w", err)
	}
	for _, want := range config.Destinations {
		if !slices.ContainsFunc(groups, func(g group) bool { return matches(want, g.ID, g.Name) }) {
			log.Warn().Str("destination", want).Msg("Configured destination is not in the Fivetran account, or the API key cannot see it")
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })

	for _, g := range groups {
		if len(config.Destinations) > 0 && !slices.ContainsFunc(config.Destinations, func(want string) bool { return matches(want, g.ID, g.Name) }) {
			continue
		}
		if err := d.discoverGroup(ctx, c, g); err != nil {
			return nil, err
		}
	}

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Fivetran discovery completed")
	return d.result, nil
}

func (d *discovery) discoverGroup(ctx context.Context, c *client, g group) error {
	// Fivetran gives a destination the ID of its group. A group whose destination was never set up has none.
	dest, err := c.getDestination(ctx, g.ID)
	if err != nil {
		if !isNotFound(err) {
			return fmt.Errorf("reading Fivetran destination %s: %w", g.ID, err)
		}
		dest = &destination{ID: g.ID, GroupID: g.ID}
	}
	destMRN := d.config.AssetMRN(destinationType, provider, g.ID)
	d.addAsset(destMRN, destinationType, g.Name, []string{provider}, destinationMetadata(g, dest), nil)

	conns, err := c.listConnections(ctx, g.ID, d.config.PageSize)
	if err != nil {
		return fmt.Errorf("listing connections of Fivetran destination %s: %w", g.Name, err)
	}
	sort.Slice(conns, func(i, j int) bool { return conns[i].ID < conns[j].ID })
	for _, listed := range conns {
		if err := d.discoverConnection(ctx, c, g, dest, destMRN, listed.ID); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) discoverConnection(ctx context.Context, c *client, g group, dest *destination, destMRN, id string) error {
	conn, err := c.getConnection(ctx, id)
	if err != nil {
		return fmt.Errorf("reading Fivetran connection %s: %w", id, err)
	}
	schemas, err := c.getSchemas(ctx, id)
	if err != nil {
		// A connection whose schema has never been captured has no schema config yet, and so syncs no tables.
		if !isNotFound(err) {
			return fmt.Errorf("reading the schema config of Fivetran connection %s: %w", conn.Schema, err)
		}
		schemas = &schemasResponse{}
	}

	connMRN := d.config.AssetMRN(pipelineType, provider, conn.ID)
	d.addAsset(connMRN, pipelineType, conn.Schema, []string{provider}, connectionMetadata(g, conn, schemas), nil)
	d.link(destMRN, connMRN, "CONTAINS", nil)

	for _, schemaName := range sortedKeys(schemas.Schemas) {
		sc := schemas.Schemas[schemaName]
		if !sc.Enabled {
			continue
		}
		for _, tableName := range sortedKeys(sc.Tables) {
			tc := sc.Tables[tableName]
			if !tc.Enabled {
				continue
			}
			if err := d.discoverTable(ctx, c, g, dest, conn, connMRN, schemaName, sc, tableName, tc); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *discovery) discoverTable(ctx context.Context, c *client, g group, dest *destination, conn *connection, connMRN, schemaName string, sc schemaConfig, tableName string, tc tableConfig) error {
	columns := tc.Columns
	if d.config.IncludeColumns && tc.SupportsColumnsConfig {
		cols, err := c.getColumns(ctx, conn.ID, schemaName, tableName)
		if err != nil {
			return fmt.Errorf("reading the columns of %s.%s in Fivetran connection %s: %w", schemaName, tableName, conn.Schema, err)
		}
		columns = cols
	}

	destName := tc.NameInDestination
	if destName == "" {
		destName = tableName
	}
	destSchema := sc.NameInDestination
	if destSchema == "" {
		destSchema = schemaName
	}

	destMRN := ""
	if wt, ok := destinationTable(dest.Service, dest.Config, destSchema, destName); ok {
		destMRN = tableMRN(wt, d.destinationZone(g, conn, wt.Provider))
		if d.config.IncludeDestinationTables {
			metadata := map[string]any{
				"fivetran_connection_id": conn.ID,
				"source_schema":          schemaName,
				"source_table":           tableName,
			}
			setString(metadata, "fivetran_sync_mode", tc.SyncMode)
			d.addAsset(destMRN, tableType, destName, []string{wt.Provider}, metadata, destinationColumns(columns))
		}
	} else if dest.Service != "" {
		log.Debug().Str("service", dest.Service).Msg("No Marmot plugin names tables in this destination; its tables get no lineage")
	}

	if !d.config.DiscoverLineage {
		return nil
	}
	if destMRN != "" {
		d.link(connMRN, destMRN, "PRODUCES", nil)
	}
	st, ok := sourceTable(conn.Service, conn.Config, schemaName, tableName)
	if !ok {
		return nil
	}
	srcMRN := tableMRN(st, d.connectionZone(conn, st.Provider))
	d.link(srcMRN, connMRN, "FEEDS", nil)
	if destMRN != "" {
		if cols := columnLineage(columns); len(cols) > 0 {
			d.link(srcMRN, destMRN, "DEPENDS_ON", &pluginsdk.LineageEdge{JobMRN: connMRN, ColumnLineage: cols})
		}
	}
	return nil
}

// columnLineage maps each synced source column to the destination column it lands in.
func columnLineage(columns map[string]columnConfig) []pluginsdk.ColumnEdge {
	var out []pluginsdk.ColumnEdge
	for _, name := range sortedKeys(columns) {
		col := columns[name]
		if !col.Enabled {
			continue
		}
		edge := pluginsdk.ColumnEdge{FromColumns: []string{name}, ToColumn: destColumnName(name, col)}
		if col.Hashed {
			edge.Transform = "hashed"
		}
		out = append(out, edge)
	}
	return out
}

// destinationColumn is a column of a table Fivetran writes. Fivetran does not say whether a column is nullable, so no nullability is sent.
type destinationColumn struct {
	Name         string `json:"column_name"`
	DataType     string `json:"data_type"`
	PrimaryKey   bool   `json:"is_primary_key,omitempty"`
	Hashed       bool   `json:"hashed,omitempty"`
	SourceColumn string `json:"source_column"`
}

func destinationColumns(columns map[string]columnConfig) []destinationColumn {
	var out []destinationColumn
	for _, name := range sortedKeys(columns) {
		col := columns[name]
		if !col.Enabled {
			continue
		}
		dataType := col.TargetDataType
		if dataType == "" {
			dataType = "unknown"
		}
		out = append(out, destinationColumn{Name: destColumnName(name, col), DataType: dataType, PrimaryKey: col.IsPrimaryKey, Hashed: col.Hashed, SourceColumn: name})
	}
	return out
}

func destColumnName(name string, col columnConfig) string {
	if col.NameInDestination != "" {
		return col.NameInDestination
	}
	return name
}

func destinationMetadata(g group, dest *destination) map[string]any {
	m := map[string]any{"destination_id": g.ID}
	setString(m, "service", dest.Service)
	setString(m, "region", dest.Region)
	setString(m, "setup_status", dest.SetupStatus)
	setString(m, "time_zone_offset", dest.TimeZoneOffset)
	setString(m, "created_at", g.CreatedAt)
	for _, key := range []string{"host", "database", "project_id", "catalog"} {
		setString(m, key, str(dest.Config, key))
	}
	return m
}

func connectionMetadata(g group, conn *connection, schemas *schemasResponse) map[string]any {
	m := map[string]any{
		"connection_id":  conn.ID,
		"destination":    g.Name,
		"destination_id": g.ID,
		"paused":         conn.Paused,
	}
	setString(m, "service", conn.Service)
	setString(m, "schema", conn.Schema)
	setString(m, "setup_state", conn.Status.SetupState)
	if conn.SyncFrequency > 0 {
		m["sync_frequency"] = conn.SyncFrequency
	}
	setString(m, "schedule_type", conn.ScheduleType)
	setString(m, "daily_sync_time", conn.DailySyncTime)
	setString(m, "schema_change_handling", schemas.SchemaChangeHandling)
	setString(m, "created_at", conn.CreatedAt)
	// Only these two settings are read from the source config: the rest may hold credentials.
	setString(m, "source_host", str(conn.Config, "host"))
	setString(m, "source_database", str(conn.Config, "database"))
	return m
}

func (d *discovery) addAsset(mrnValue, assetType, name string, providers []string, metadata map[string]any, columns []destinationColumn) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: providers,
		Metadata:  metadata,
		Tags:      d.config.Tags,
	}
	if len(columns) > 0 {
		if err := pluginsdk.SetColumns(&asset, columns); err != nil {
			// Only strings and bools go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

// link records an edge once, however many tables lead to it.
func (d *discovery) link(source, target, edgeType string, extra *pluginsdk.LineageEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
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

// destinationZone is the zone of a destination's warehouse: the connection's own mapping for the provider first, then the destination's.
func (d *discovery) destinationZone(g group, conn *connection, otherProvider string) string {
	if zone := d.connectionZone(conn, otherProvider); zone != "" {
		return zone
	}
	for key, zone := range d.config.DestinationMap {
		if matches(key, g.ID, g.Name) {
			return strings.TrimSpace(zone)
		}
	}
	return ""
}

// connectionZone looks a connection and provider up in connection_map, ignoring case.
func (d *discovery) connectionZone(conn *connection, otherProvider string) string {
	for key, providers := range d.config.ConnectionMap {
		if !matches(key, conn.ID, conn.Schema) {
			continue
		}
		for p, zone := range providers {
			if strings.EqualFold(p, otherProvider) {
				return strings.TrimSpace(zone)
			}
		}
	}
	return ""
}

// matches reports whether a configured name is an object's ID or, ignoring case, its name.
func matches(want, id, name string) bool {
	want = strings.TrimSpace(want)
	return want == id || strings.EqualFold(want, name)
}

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

// errStale is returned when a connection has moved on since its tool was planned.
var errStale = errors.New("the connection has changed since the tool was planned; plan it again")
