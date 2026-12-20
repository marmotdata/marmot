// Package cube catalogues a Cube semantic layer, Cube Core or Cube Cloud, through its REST API: cubes and views with their measures, dimensions, segments, hierarchies, joins and pre-aggregations, with lineage from warehouse tables to cubes, between joined cubes and from cubes to the views built on them. It previews a cube's data, offers read tools that run a semantic query and show the SQL Cube generates for one, and a tool that builds a pre-aggregation now.
package cube

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Cube"
	cubeType = "Cube"
	viewType = "View"
)

// Config for the Cube plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	BaseURL   string `json:"base_url" label:"Cube API URL" description:"Address of your Cube deployment's REST API, such as https://example.cubecloud.dev or http://localhost:4000. The plugin adds /cubejs-api/v1 unless the address already ends in /v1." validate:"required"`
	APISecret string `json:"api_secret,omitempty" label:"API secret" description:"Cube's API secret, CUBEJS_API_SECRET. The plugin signs a short-lived token with it for each call. Leave it empty to give a token instead." sensitive:"true"`
	APIToken  string `json:"api_token,omitempty" label:"API token" description:"A token Cube accepts, signed with its API secret. Used only when no API secret is set." sensitive:"true" show_when:"api_secret:unset"`

	SecurityContext map[string]string `json:"security_context,omitempty" group:"Authentication" label:"Security context" description:"Claims to put in the token the plugin signs, for deployments that choose a tenant or data source from the security context." show_when:"api_secret:set"`

	IncludeMembers  bool   `json:"include_members" group:"Discovery" label:"Members" description:"Record each cube's and view's measures and dimensions as its columns." default:"true"`
	DiscoverLineage bool   `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link warehouse tables to cubes, joined cubes to each other and cubes to views. Finding a cube's table asks Cube for the SQL of one query per cube, which runs nothing in the warehouse." default:"true"`
	DBType          string `json:"db_type,omitempty" group:"Discovery" label:"Warehouse type" description:"The type of Cube's default data source, CUBEJS_DB_TYPE. Needed to link warehouse tables to cubes." validate:"omitempty,oneof=postgres redshift snowflake bigquery databricks-jdbc mysql mssql clickhouse"`
	DBName          string `json:"db_name,omitempty" group:"Discovery" label:"Warehouse database" description:"The database Cube connects to, CUBEJS_DB_NAME. For BigQuery, the project ID; for Databricks, the Unity Catalog catalog." show_when:"db_type:set"`
	DBHost          string `json:"db_host,omitempty" group:"Discovery" label:"Warehouse host" description:"The host Cube connects to, CUBEJS_DB_HOST, which Marmot uses to place the tables when no warehouse zone is set." show_when:"db_type:set"`
	DBPort          string `json:"db_port,omitempty" group:"Discovery" label:"Warehouse port" description:"The port Cube connects to, CUBEJS_DB_PORT. Leave empty for the warehouse's default." show_when:"db_type:set"`
	WarehouseZone   string `json:"warehouse_zone,omitempty" group:"Advanced" label:"Warehouse zone" description:"Marmot zone of the warehouse's own plugin, when it sets one, so table lineage lands on the tables it catalogs." show_when:"db_type:set"`

	AllowPreAggregationBuilds bool `json:"allow_pre_aggregation_builds" group:"Advanced" label:"Allow pre-aggregation builds" description:"Let tasks build a pre-aggregation now. Off allows no changes to Cube." default:"false"`

	apiRoot string
}

// Example configuration for the plugin
var _ = `
base_url: "https://example.cubecloud.dev"
api_secret: "${CUBEJS_API_SECRET}"
db_type: "snowflake"
db_name: "ANALYTICS"
tags:
  - "cube"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "cube",
		MarmotVersion: ">=0.13.0",
		Name:          "Cube",
		Description:   "Discover cubes and views with their measures, dimensions and pre-aggregations from a Cube semantic layer, with lineage from warehouse tables",
		Icon:          "cube",
		Category:      "transformation",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CubeFields{}, cubeType, "Cube cube metadata fields"),
			pluginsdk.AssetSchemaOf(ViewFields{}, viewType, "Cube view metadata fields"),
		},
	}
}

// Source implements the Cube plugin.
type Source struct {
	// httpClient replaces the SDK's HTTP client and now the clock. Only tests set them.
	httpClient *http.Client
	now        func() time.Time
}

var (
	_ pluginsdk.Source      = (*Source)(nil)
	_ pluginsdk.Toolset     = (*Source)(nil)
	_ pluginsdk.DataFetcher = (*Source)(nil)
)

// loadConfig decodes, defaults and checks a raw config without calling Cube. Discovery, tools and previews share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// ApplyDefaults sets each default only when its key is absent from rawConfig, so a bool that defaults to true can still be turned off.
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.APISecret == "" && strings.TrimSpace(config.APIToken) == "" {
		return nil, errors.New("set api_secret, or api_token when the plugin should not sign its own tokens")
	}
	root, err := parseBaseURL(config.BaseURL)
	if err != nil {
		return nil, err
	}
	config.apiRoot = root
	return config, nil
}

// parseBaseURL accepts an http or https address with no credentials, query or fragment and returns the REST API root under it.
func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("base_url must be an http or https address such as https://example.cubecloud.dev")
	}
	path := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/v1"):
		// A deployment with its own API path is given in full.
	case strings.HasSuffix(path, "/cubejs-api"):
		path += "/v1"
	default:
		path += "/cubejs-api/v1"
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + path, nil
}

func (s *Source) client(ctx context.Context, config *Config) (*client, error) {
	h := s.httpClient
	if h == nil {
		h = pluginsdk.HTTPClient(ctx)
	} else {
		copied := *h
		h = &copied
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	return newClient(h, config, now())
}

// Validate validates the plugin configuration without calling Cube.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config *Config
	c      *client
	result *pluginsdk.DiscoveryResult
	assets map[string]bool
	edges  map[string]bool
}

// Discover catalogues the cubes and views Cube's meta endpoint returns.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return nil, err
	}
	meta, err := c.meta(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the data model: %w", err)
	}
	d := &discovery{
		config: config,
		c:      c,
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		assets: map[string]bool{},
		edges:  map[string]bool{},
	}
	cubes := append([]metaCube{}, meta.Cubes...)
	sort.Slice(cubes, func(i, j int) bool { return cubes[i].Name < cubes[j].Name })

	for _, cube := range cubes {
		if cube.isView() {
			d.addView(cube)
			continue
		}
		if err := d.addCube(ctx, cube); err != nil {
			return nil, err
		}
	}
	if config.DiscoverLineage {
		for _, cube := range cubes {
			target := d.mrnFor(cube)
			if cube.isView() {
				for _, src := range viewCubes(cube) {
					d.link(config.AssetMRN(cubeType, provider, src), target, "FEEDS")
				}
				continue
			}
			for _, j := range cube.Joins {
				// The joined cube's data reaches queries on this one.
				d.link(config.AssetMRN(cubeType, provider, j.Name), target, "DEPENDS_ON")
			}
		}
	}
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Cube discovery completed")
	return d.result, nil
}

func (d *discovery) mrnFor(c metaCube) string {
	if c.isView() {
		return d.config.AssetMRN(viewType, provider, c.Name)
	}
	return d.config.AssetMRN(cubeType, provider, c.Name)
}

func (d *discovery) addCube(ctx context.Context, cube metaCube) error {
	m := map[string]any{"cube_name": cube.Name, "public": cube.isPublic()}
	setString(m, "title", cube.Title)
	setString(m, "file_name", cube.FileName)
	setList(m, "joins", joinNames(cube.Joins))
	setList(m, "segments", shortNames(cube.Segments))
	setList(m, "hierarchies", hierarchyNames(cube.Hierarchies))
	setList(m, "pre_aggregations", preAggregationNames(cube.PreAggregations))
	if len(cube.Meta) > 0 {
		m["meta"] = cube.Meta
	}
	mrnValue := d.mrnFor(cube)

	var tableEdge string
	if d.config.DiscoverLineage {
		table, dataSource, err := d.cubeTable(ctx, cube)
		if err != nil {
			return err
		}
		setString(m, "sql_table", table)
		setString(m, "data_source", dataSource)
		if table != "" && d.config.DBType != "" && (dataSource == "" || dataSource == "default") {
			w := warehouse{Type: d.config.DBType, Host: d.config.DBHost, Port: d.config.DBPort, Database: d.config.DBName}
			if wt, ok := warehouseTableFor(w, table); ok {
				tableEdge = tableMRN(wt, strings.TrimSpace(d.config.WarehouseZone))
			} else {
				log.Debug().Str("cube", cube.Name).Str("table", table).Msg("The cube's table cannot be named in Marmot; it gets no warehouse lineage")
			}
		}
	}
	d.addAsset(mrnValue, cubeType, cube, m)
	if tableEdge != "" {
		d.link(tableEdge, mrnValue, "FEEDS")
	}
	return nil
}

func (d *discovery) addView(view metaCube) {
	m := map[string]any{"view_name": view.Name, "public": view.isPublic()}
	setString(m, "title", view.Title)
	setString(m, "file_name", view.FileName)
	setList(m, "cubes", viewCubes(view))
	setList(m, "segments", shortNames(view.Segments))
	setList(m, "hierarchies", hierarchyNames(view.Hierarchies))
	if len(view.Meta) > 0 {
		m["meta"] = view.Meta
	}
	d.addAsset(d.mrnFor(view), viewType, view, m)
}

// cubeTable asks Cube for the SQL of a one-member query on the cube and reads the table it names for the cube. Cube compiles the query without running it. A query on a cube the token may not query is refused by Cube; for a cube that is not public that is expected, and the cube gets no table.
func (d *discovery) cubeTable(ctx context.Context, cube metaCube) (string, string, error) {
	q, ok := probeQuery(cube)
	if !ok {
		return "", "", nil
	}
	resp, err := d.c.generatedSQL(ctx, q)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && !cube.isPublic() {
			log.Debug().Str("cube", cube.Name).Err(err).Msg("Cube does not give the SQL of a cube that is not public; it gets no warehouse lineage")
			return "", "", nil
		}
		return "", "", fmt.Errorf("reading the SQL of cube %s: %w", cube.Name, err)
	}
	candidates := []string{statementText(resp.SQL.SQL)}
	// A query a pre-aggregation answers reads its table; the pre-aggregation's own SQL still reads the cube's source.
	for _, p := range resp.SQL.PreAggregations {
		candidates = append(candidates, statementText(p.SQL))
	}
	for _, sql := range candidates {
		if table, ok := tableForCube(sql, cube.Name); ok {
			return table, resp.SQL.DataSource, nil
		}
	}
	return "", resp.SQL.DataSource, nil
}

// probeQuery is the smallest query on a cube: its primary key, else its first dimension, else its first measure.
func probeQuery(cube metaCube) (semanticQuery, bool) {
	for _, dim := range cube.Dimensions {
		if dim.PrimaryKey {
			return semanticQuery{Dimensions: []string{dim.Name}, Limit: 1}, true
		}
	}
	if len(cube.Dimensions) > 0 {
		return semanticQuery{Dimensions: []string{cube.Dimensions[0].Name}, Limit: 1}, true
	}
	if len(cube.Measures) > 0 {
		return semanticQuery{Measures: []string{cube.Measures[0].Name}, Limit: 1}, true
	}
	return semanticQuery{}, false
}

// memberColumn is a measure or dimension recorded as a column.
type memberColumn struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Description string `json:"description,omitempty"`
	PrimaryKey  bool   `json:"is_primary_key,omitempty"`
	MemberKind  string `json:"member_kind"`
	Aggregation string `json:"aggregation,omitempty"`
	Title       string `json:"title,omitempty"`
	AliasOf     string `json:"alias_of,omitempty"`
	Hidden      bool   `json:"hidden,omitempty"`
}

func columns(c metaCube) []memberColumn {
	var cols []memberColumn
	add := func(m metaMember, kind string) {
		col := memberColumn{
			Name:        shortName(m.Name),
			DataType:    orDefault(m.Type, "unknown"),
			Description: m.Description,
			PrimaryKey:  m.PrimaryKey,
			MemberKind:  kind,
			Title:       m.ShortTitle,
			AliasOf:     m.AliasMember,
			Hidden:      !m.isPublic(),
		}
		if kind == "measure" {
			col.Aggregation = m.AggType
		}
		cols = append(cols, col)
	}
	for _, m := range c.Dimensions {
		add(m, "dimension")
	}
	for _, m := range c.Measures {
		add(m, "measure")
	}
	return cols
}

func (d *discovery) addAsset(mrnValue, assetType string, c metaCube, metadata map[string]any) {
	if d.assets[mrnValue] {
		return
	}
	d.assets[mrnValue] = true
	name := c.Name
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      d.config.Tags,
	}
	if c.Description != "" {
		desc := c.Description
		asset.Description = &desc
	}
	if d.config.IncludeMembers {
		if cols := columns(c); len(cols) > 0 {
			if err := pluginsdk.SetColumns(&asset, cols); err != nil {
				// Only strings and bools go in.
				panic(fmt.Sprintf("encoding columns: %v", err))
			}
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

// link records an edge once. An edge between two of the plugin's own assets is sent only when both are in the run; an edge from a warehouse table always goes.
func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target || !d.assets[target] {
		return
	}
	if !d.assets[source] && !strings.HasPrefix(source, "mrn://asset/table/") {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// viewCubes are the cubes a view takes members from, read from each member's alias: "orders.count", or "orders.customers.country" for a member reached through a join path, where the cube is the last level before the member.
func viewCubes(view metaCube) []string {
	seen := map[string]bool{}
	var out []string
	for _, members := range [][]metaMember{view.Measures, view.Dimensions, view.Segments} {
		for _, m := range members {
			parts := strings.Split(m.AliasMember, ".")
			if len(parts) < 2 {
				continue
			}
			c := parts[len(parts)-2]
			if c != "" && !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

func shortName(member string) string {
	if i := strings.LastIndexByte(member, '.'); i >= 0 {
		return member[i+1:]
	}
	return member
}

func shortNames(members []metaMember) []string {
	var out []string
	for _, m := range members {
		out = append(out, shortName(m.Name))
	}
	return out
}

func joinNames(joins []metaJoin) []string {
	var out []string
	for _, j := range joins {
		out = append(out, j.Name)
	}
	sort.Strings(out)
	return out
}

func hierarchyNames(hs []metaHierarchy) []string {
	var out []string
	for _, h := range hs {
		levels := make([]string, len(h.Levels))
		for i, l := range h.Levels {
			levels[i] = shortName(l)
		}
		out = append(out, shortName(h.Name)+": "+strings.Join(levels, " > "))
	}
	return out
}

func preAggregationNames(ps []preAggregation) []string {
	var out []string
	for _, p := range ps {
		if p.Type != "" {
			out = append(out, p.Name+" ("+p.Type+")")
		} else {
			out = append(out, p.Name)
		}
	}
	return out
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func setList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
