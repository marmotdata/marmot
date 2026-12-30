// Package grafana discovers dashboards, panels and data sources from
// Grafana, and links charts to the tables their SQL queries read. Its read
// tools query metrics, logs and alerts through Grafana's data sources.
package grafana

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// providerName is the provider string of every asset this plugin
// creates and the service component of their MRNs.
const providerName = "Grafana"

// Config for the Grafana plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Host      string `json:"host" description:"Grafana URL, for example https://grafana.company.com" validate:"required,url"`
	APIKey    string `json:"api_key,omitempty" label:"Service account token" description:"Token of a Grafana service account with the Viewer role, starting glsa_" sensitive:"true"`
	TokenFile string `json:"token_file,omitempty" file:"true" label:"Token file" description:"Path to a file holding a token, read on every request, such as a runner's own Kubernetes service account token that Grafana's JWT sign-in trusts"`
	// Audience signs in with Marmot's own identity: the host mints a
	// token on every call, which Grafana's JWT sign-in verifies against
	// Marmot's published keys. Whatever it is set to, the token's audience
	// is Grafana's origin (pluginsdk.DeriveAudience), so a token is only
	// ever good for the Grafana it is sent to.
	Audience      string `json:"audience,omitempty" label:"Audience" hidden:"true"`
	VerifySSL     bool   `json:"verify_ssl" group:"Advanced" label:"Verify TLS certificates" description:"Check the Grafana host's TLS certificate" default:"true"`
	CACertificate string `json:"ca_certificate,omitempty" group:"Advanced" label:"CA certificate" description:"PEM certificate of the CA that signed the Grafana host's certificate, for a private CA. Replaces the system roots"`

	IncludePanels      bool `json:"include_panels" group:"Discovery" description:"Discover dashboard panels as Chart assets" default:"true"`
	IncludeDatasources bool `json:"include_datasources" group:"Discovery" description:"Discover data sources as DataSource assets" default:"true"`
	IncludeAlertRules  bool `json:"include_alert_rules" group:"Discovery" description:"Discover Grafana-managed alert rules as AlertRule assets" default:"true"`
	DiscoverLineage    bool `json:"discover_lineage" group:"Discovery" description:"Link charts, dashboards and alert rules to the tables their queries read, or to their data source when a query names no table" default:"true"`
	PageSize           int  `json:"page_size" group:"Advanced" description:"Dashboards per search request" default:"100" validate:"min=1,max=5000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what the tools read, and the folders the alerting tools act in. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner"`
}

// loadConfig decodes, defaults and checks a raw config without calling
// Grafana. Discovery and the tools share it, since the host starts a
// fresh plugin process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}

	pluginsdk.ApplyDefaults(config, rawConfig)

	// Every API path is joined onto the host, so a copied-from-the-browser
	// trailing slash would produce //api/... which Grafana serves as HTML.
	config.Host = strings.TrimSuffix(strings.TrimSpace(config.Host), "/")

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	set := 0
	for _, v := range []string{config.APIKey, config.TokenFile, config.Audience} {
		if v != "" {
			set++
		}
	}
	switch {
	case set > 1:
		return nil, errors.New("api_key, token_file and audience are mutually exclusive: set one")
	case set == 0:
		return nil, errors.New("api_key, token_file or audience is required")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// Example configuration for the plugin
var _ = `
host: "https://grafana.company.com"
api_key: "glsa_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx_xxxxxxxx"
include_panels: true
include_datasources: true
include_alert_rules: true
discover_lineage: true
tags:
  - "grafana"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "grafana",
		MarmotVersion: ">=0.17.0",
		Name:          "Grafana",
		Description:   "Discover dashboards, panels, alert rules and data sources from Grafana, query metrics, logs and alerts through its data sources, and silence alerts and annotate dashboards in allowed folders",
		Icon:          "grafana",
		Category:      "dashboard",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		// Grafana's JWT sign-in trusts Marmot's own identity, so no service
		// account token is created or rotated: the host mints a token bound
		// to this Grafana on every call, wherever Marmot runs. A runner can
		// present an identity of its own through a token file instead.
		SignIn: signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GrafanaDashboardFields{}, "Dashboard",
				"The metadata fields the Grafana plugin emits for Dashboard assets."),
			pluginsdk.AssetSchemaOf(GrafanaChartFields{}, "Chart",
				"The metadata fields emitted for Chart assets, one per dashboard panel."),
			pluginsdk.AssetSchemaOf(GrafanaDatasourceFields{}, "Datasource",
				"The metadata fields emitted for DataSource assets. Credentials are never read."),
			pluginsdk.AssetSchemaOf(GrafanaAlertRuleFields{}, "AlertRule",
				"The metadata fields emitted for AlertRule assets, one per Grafana-managed alert rule. Queries are never recorded."),
		},
	}
}

// grafanaTrust is what a Grafana admin sets so Grafana's JWT sign-in
// accepts this pipeline's tokens: Marmot's keys and issuer, this Grafana as
// the audience, and this pipeline as the only subject, signing in as a
// Viewer. The host fills in the placeholders. The role is join(”, ['Viewer'])
// rather than the literal 'Viewer': grafana.ini strips a value's outer quotes,
// which leaves Viewer as a claim name that never matches, so strict sign-in fails.
var grafanaTrust = []pluginsdk.TrustStep{
	{
		Title:    "Turn on JWT sign-in in grafana.ini",
		Text:     "Grafana fetches Marmot's keys from the key set URL. Where it cannot reach Marmot, save them to a file and set jwk_set_file instead.",
		Filename: "grafana.ini",
		Language: "ini",
		Code: `[auth.jwt]
enabled = true
header_name = Authorization
username_claim = sub
auto_sign_up = true
jwk_set_url = {{jwks_uri}}
expect_claims = {"iss": "{{issuer}}", "aud": ["{{audience}}"], "sub": "{{subject}}"}
role_attribute_path = join('', ['Viewer'])
role_attribute_strict = true`,
	},
	{Title: "Restart Grafana"},
}

// signInMethods are the ways a Grafana source signs in, Marmot's own
// identity first.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Federation: &pluginsdk.FederatedSignIn{
			Kind: pluginsdk.FederationBearer, AudienceFrom: "host", Trust: grafanaTrust,
		}},
		{ID: "token", Label: "Service account token", Description: "Paste a token made in Grafana.", Fields: []string{"api_key"}, Required: []string{"api_key"}},
		{ID: "token_file", Label: "Token file", Description: "Read a token from a file where the plugin runs.", Fields: []string{"token_file"}, Required: []string{"token_file"}},
	}
}

// Source represents the Grafana plugin.
type Source struct {
	config *Config
	// now stands in for the clock in tests of the tools' time ranges.
	now func() time.Time
	// tick, when set, replaces the trigger's poll interval in tests.
	tick time.Duration
}

// Validate validates and normalises the plugin configuration.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	// Grafana still accepts the API keys it deprecated in 9.1, so an
	// unfamiliar token is worth a warning but not a refusal.
	if config.APIKey != "" && !strings.HasPrefix(config.APIKey, "glsa_") {
		log.Warn().Msg("api_key does not look like a service account token (expected a glsa_ prefix)")
	}

	// The audience is bound to the host the token goes to, never taken
	// from the config: the host derives it the same way before minting.
	if audience, federated, err := pluginsdk.DeriveAudience(signInMethods(), rawConfig); err != nil {
		return nil, err
	} else if federated {
		pluginsdk.SetAudience(rawConfig, audience)
		config.Audience = audience
	}

	s.config = config
	return rawConfig, nil
}

// Discover discovers Grafana dashboards, panels and data sources.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot
	// rely on state set by an earlier Validate call.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	reached := &reachedAddresses{}
	ctx = reached.watch(ctx)

	c, err := newConfigClient(ctx, s.config)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config:    s.config,
		client:    c,
		library:   make(map[string]*panel),
		seenEdges: make(map[string]bool),
		watches:   make(map[int]watching),
	}

	log.Debug().Str("host", s.config.Host).Msg("Starting Grafana discovery")

	// The dashboard listing is the first call, so a wrong host or token
	// fails the run here instead of producing an empty catalog.
	hits, err := d.client.searchDashboards(ctx, s.config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing dashboards: %w", err)
	}
	log.Debug().Int("count", len(hits)).Msg("Found dashboards")

	// Data sources are read even when they are not catalogued: a chart
	// records the data source it queries, and SQL lineage needs the
	// source's type. A token that may not list them still yields
	// dashboards and charts, just without those details.
	var notRead []pluginsdk.NotRead
	sources, err := d.client.datasources(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to list data sources")
		if s.config.IncludeDatasources {
			notRead = append(notRead, pluginsdk.NotRead{Type: "DataSource", Reason: "The data sources could not be listed. The token may lack the right to read them."})
		}
	}
	d.index = indexDatasources(sources)

	if s.config.IncludeDatasources {
		for _, ds := range sources {
			d.assets = append(d.assets, d.datasourceAsset(ds))
		}
		log.Debug().Int("count", len(sources)).Msg("Discovered data sources")
	}

	dashboards, unread := 0, 0
	var lastErr error
	for _, hit := range hits {
		resp, err := d.client.dashboard(ctx, hit.UID)
		var refused *apiError
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			log.Warn().Err(err).Str("uid", hit.UID).Str("title", hit.Title).Msg("Failed to read dashboard, cataloguing its name only")
			unread++
			lastErr = err
			listed := d.listedDashboard(hit)
			d.assets = append(d.assets, listed)
			// An older Marmot would fail the run for it
			if pluginsdk.AcceptsNotRead(ctx) {
				notRead = append(notRead, pluginsdk.NotRead{Under: *listed.MRN, Reason: fmt.Sprintf("The dashboard %q could not be read.", *listed.Name)})
			}
			continue
		}
		d.discoverDashboard(ctx, resp)
		dashboards++
	}

	// With no dashboard read at all, their names would only replace what earlier runs found.
	if unread > 0 && dashboards == 0 {
		return nil, fmt.Errorf("no dashboard could be read: %w", lastErr)
	}

	// A rule listing that fails fails the run, so a refused read never
	// reads as every rule removed.
	if s.config.IncludeAlertRules {
		if err := d.discoverAlertRules(ctx); err != nil {
			return nil, fmt.Errorf("listing alert rules: %w", err)
		}
	}
	d.pointAt()

	log.Info().
		Int("dashboards", dashboards).
		Int("assets", len(d.assets)).
		Int("lineages", len(d.lineage)).
		Msg("Grafana discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:       d.assets,
		Lineage:      d.lineage,
		NotRead:      notRead,
		ZoneBindings: zoneBindings(s.config),
		ReachedAt:    reached.at(s.config.Host),
	}, nil
}

// discovery accumulates the output of one Discover call.
type discovery struct {
	config *Config
	client *client
	index  *datasourceIndex

	// library caches shared panels by uid. A nil entry records that
	// the panel could not be read, so it is not requested again.
	library map[string]*panel

	// watches is what each dashboard and rule names, by its place in assets.
	watches map[int]watching

	assets    []pluginsdk.Asset
	lineage   []pluginsdk.LineageEdge
	seenEdges map[string]bool
}

// link records an edge once, however many panels produce it.
func (d *discovery) link(source, target, edgeType string) {
	key := source + "|" + target + "|" + edgeType
	if d.seenEdges[key] {
		return
	}
	d.seenEdges[key] = true
	d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// discoverDashboard creates the Dashboard asset, a Chart per panel, and
// the edges between them, their data sources and the tables they read.
func (d *discovery) discoverDashboard(ctx context.Context, resp *dashboardResponse) {
	dash := resp.Dashboard
	meta := resp.Meta

	name := dashboardName(resp)
	dashMRN := d.assetMRN("Dashboard", name)
	dashURL := d.config.Host + meta.URL

	panels := d.chartPanels(ctx, dash)

	version := dash.Version
	if version == 0 {
		version = meta.Version
	}

	metadata := map[string]any{
		"uid":         dash.UID,
		"url":         dashURL,
		"folder":      meta.FolderTitle,
		"folder_uid":  meta.FolderUID,
		"version":     version,
		"created":     meta.Created,
		"updated":     meta.Updated,
		"created_by":  meta.CreatedBy,
		"updated_by":  meta.UpdatedBy,
		"provisioned": meta.Provisioned,
		"refresh":     string(dash.Refresh),
		"time_from":   dash.Time.From,
		"time_to":     dash.Time.To,
		"panel_count": len(panels),
	}
	if dash.ID > 0 {
		metadata["id"] = dash.ID
	}
	if dash.SchemaVersion > 0 {
		metadata["schema_version"] = dash.SchemaVersion
	}
	if len(dash.Tags) > 0 {
		metadata["tags"] = dash.Tags
	}
	metadata = cleanMetadata(metadata)

	d.assets = append(d.assets, pluginsdk.Asset{
		Name:          &name,
		MRN:           &dashMRN,
		Type:          "Dashboard",
		Providers:     []string{providerName},
		Description:   optional(dash.Description),
		Metadata:      metadata,
		Tags:          mergeTags(pluginsdk.InterpolateTags(d.config.Tags, metadata), dash.Tags),
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Open in Grafana", URL: dashURL}},
		Sources:       d.sources(metadata),
	})
	board := len(d.assets) - 1

	log.Debug().Str("dashboard", name).Int("panels", len(panels)).Msg("Discovered dashboard")

	taken := make(map[string]bool)
	var watches watching
	var vars variables
	if d.config.DiscoverLineage {
		vars = d.readVariables(dash)
	}
	for _, p := range panels {
		queries := queriesOf(p, d.index)

		chartMRN := ""
		if d.config.IncludePanels {
			chart := d.chartAsset(resp, name, p, queries, taken)
			chartMRN = *chart.MRN
			d.assets = append(d.assets, chart)
			d.link(dashMRN, chartMRN, "CONTAINS")

			if d.config.IncludeDatasources {
				for _, ds := range distinctDatasources(p, queries, d.index) {
					d.link(d.assetMRN("DataSource", ds.Name), chartMRN, "FEEDS")
				}
			}
		}

		if !d.config.DiscoverLineage {
			continue
		}
		d.panelWatches(&watches, queries, vars)
		for _, q := range queries {
			tables := readTables(q.datasourceType(), q.ds, q.target, q.sql())
			for _, tableMRN := range tables {
				if chartMRN != "" {
					d.link(tableMRN, chartMRN, "FEEDS")
				}
				d.link(tableMRN, dashMRN, "FEEDS")
			}
			// A query that names no table, such as PromQL, still
			// depends on its data source.
			if len(tables) == 0 {
				d.linkDatasource(q.ds, dashMRN)
			}
		}
	}
	d.watches[board] = watches
}

// linkDatasource records that target reads a catalogued data source.
func (d *discovery) linkDatasource(ds *datasource, target string) {
	if ds == nil || !d.config.IncludeDatasources {
		return
	}
	d.link(d.assetMRN("DataSource", ds.Name), target, "FEEDS")
}

// chartPanels returns the panels of a dashboard that become charts,
// with rows flattened and library panels resolved.
func (d *discovery) chartPanels(ctx context.Context, dash dashboard) []panel {
	raw := dash.Panels
	for _, row := range dash.Rows {
		raw = append(raw, row.Panels...)
	}

	var out []panel
	for _, p := range flattenPanels(raw) {
		if p.LibraryPanel != nil && p.LibraryPanel.UID != "" {
			p = d.resolveLibraryPanel(ctx, p)
		}
		if !isChartPanel(p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// resolveLibraryPanel replaces a library panel reference with the
// shared panel it stands for, keeping the id the dashboard gave it.
// The reference is kept as it is when the shared panel cannot be read.
func (d *discovery) resolveLibraryPanel(ctx context.Context, p panel) panel {
	uid := p.LibraryPanel.UID

	model, cached := d.library[uid]
	if !cached {
		var err error
		model, err = d.client.libraryPanel(ctx, uid)
		if err != nil {
			log.Warn().Err(err).Str("library_panel", uid).Msg("Failed to fetch library panel")
			model = nil
		}
		d.library[uid] = model
	}
	if model == nil {
		return p
	}

	resolved := *model
	resolved.ID = p.ID
	resolved.LibraryPanel = p.LibraryPanel
	return resolved
}

// chartAsset creates the Chart asset for one panel.
func (d *discovery) chartAsset(resp *dashboardResponse, dashboardName string, p panel, queries []panelQuery, taken map[string]bool) pluginsdk.Asset {
	name := dashboardName + "/" + panelName(p)
	chartMRN := d.assetMRN("Chart", name)

	// Two panels with the same title would land on one asset, so the
	// second and later ones carry their panel id.
	if taken[chartMRN] {
		name = fmt.Sprintf("%s/%s (panel %d)", dashboardName, panelName(p), p.ID)
		chartMRN = d.assetMRN("Chart", name)
	}
	taken[chartMRN] = true

	panelURL := fmt.Sprintf("%s%s?viewPanel=%d", d.config.Host, resp.Meta.URL, p.ID)

	metadata := map[string]any{
		"panel_id":      p.ID,
		"panel_type":    p.Type,
		"chart_type":    chartType(p.Type),
		"dashboard":     resp.Dashboard.Title,
		"dashboard_uid": resp.Dashboard.UID,
		"url":           panelURL,
		"target_count":  len(p.Targets),
	}
	if ds, ref := primaryDatasource(p, queries, d.index); ds != nil {
		metadata["datasource"] = ds.Name
		metadata["datasource_type"] = ds.Type
		metadata["datasource_uid"] = ds.UID
	} else if ref != nil {
		metadata["datasource_type"] = ref.Type
		metadata["datasource_uid"] = ref.UID
	}
	metadata = cleanMetadata(metadata)

	asset := pluginsdk.Asset{
		Name:          &name,
		MRN:           &chartMRN,
		Type:          "Chart",
		Providers:     []string{providerName},
		Description:   optional(p.Description),
		Metadata:      metadata,
		Tags:          pluginsdk.InterpolateTags(d.config.Tags, metadata),
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Open in Grafana", URL: panelURL}},
		Sources:       d.sources(metadata),
	}

	if query, language := queryOf(queries); query != "" && language != "" {
		asset.Query = &query
		asset.QueryLanguage = &language
	}

	return asset
}

// datasourceAsset creates the DataSource asset for one Grafana data
// source. Nothing from secureJsonData is ever read.
func (d *discovery) datasourceAsset(ds datasource) pluginsdk.Asset {
	name := ds.Name
	dsMRN := d.assetMRN("DataSource", name)
	editURL := d.config.Host + "/connections/datasources/edit/" + url.PathEscape(ds.UID)

	metadata := cleanMetadata(map[string]any{
		"uid":        ds.UID,
		"id":         ds.ID,
		"type":       ds.Type,
		"type_name":  ds.TypeName,
		"url":        cleanAddress(ds.URL, false),
		"database":   ds.databaseName(),
		"is_default": ds.IsDefault,
		"read_only":  ds.ReadOnly,
		"access":     ds.Access,
	})

	// In direct mode the address is used by people's browsers and not by Grafana, so it could be anything there.
	var pointsAt []pluginsdk.Pointer
	if server, ok := pluginsdk.HostIdentifier(ds.URL); ok && ds.Access != "direct" {
		pointsAt = append(pointsAt, server.As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress))
	}

	return pluginsdk.Asset{
		PointsAt:      pointsAt,
		Name:          &name,
		MRN:           &dsMRN,
		Type:          "DataSource",
		Providers:     []string{providerName},
		Metadata:      metadata,
		Tags:          pluginsdk.InterpolateTags(d.config.Tags, metadata),
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Open in Grafana", URL: editURL}},
		Sources:       d.sources(metadata),
	}
}

func (d *discovery) sources(metadata map[string]any) []pluginsdk.AssetSource {
	return []pluginsdk.AssetSource{{
		Name:       providerName,
		LastSyncAt: time.Now(),
		Properties: metadata,
		Priority:   1,
	}}
}

// dashboardName is the name people read and the identity the MRN is
// built from. A dashboard in a folder is qualified by that folder,
// because Grafana only keeps titles unique within one folder. The
// General folder is Grafana's root and is left out.
func dashboardName(resp *dashboardResponse) string {
	meta := resp.Meta
	if (meta.FolderUID != "" || meta.FolderID > 0) && meta.FolderTitle != "" {
		return meta.FolderTitle + "/" + resp.Dashboard.Title
	}
	return resp.Dashboard.Title
}

// primaryDatasource is the data source recorded on a chart: the
// panel's own when it resolves, otherwise the first target's. The raw
// reference is returned alongside so a chart whose source could not be
// resolved still records what the dashboard named.
func primaryDatasource(p panel, queries []panelQuery, ix *datasourceIndex) (*datasource, *datasourceRef) {
	if ds := ix.resolve(p.Datasource); ds != nil {
		return ds, p.Datasource
	}
	for _, q := range queries {
		if q.ds != nil {
			return q.ds, q.ref
		}
	}
	return nil, p.Datasource
}

// distinctDatasources returns every catalogued data source a panel
// reads, once each: the panel's own plus any a target overrides it
// with.
func distinctDatasources(p panel, queries []panelQuery, ix *datasourceIndex) []*datasource {
	var out []*datasource
	seen := make(map[string]bool)
	add := func(ds *datasource) {
		if ds == nil || seen[ds.UID] {
			return
		}
		seen[ds.UID] = true
		out = append(out, ds)
	}

	add(ix.resolve(p.Datasource))
	for _, q := range queries {
		add(q.ds)
	}
	return out
}

// assetMRN is the single place a Grafana MRN is built. Every asset and
// every edge goes through it so the two can never drift into
// addressing the same object differently.
func (d *discovery) assetMRN(assetType, name string) string {
	return d.config.AssetMRN(assetType, providerName, name)
}

// optional returns a pointer to a non-empty string and nil otherwise,
// so an empty description is omitted rather than recorded as "".
func optional(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

// mergeTags appends extra tags to base, skipping any already present.
func mergeTags(base, extra []string) []string {
	seen := make(map[string]bool, len(base))
	out := make([]string, 0, len(base)+len(extra))
	for _, tag := range base {
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	for _, tag := range extra {
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}

// cleanMetadata removes empty values so metadata only carries what
// Grafana actually set.
func cleanMetadata(metadata map[string]any) map[string]any {
	cleaned := make(map[string]any, len(metadata))
	for k, v := range metadata {
		switch value := v.(type) {
		case nil:
			continue
		case string:
			if value == "" {
				continue
			}
		case []string:
			if len(value) == 0 {
				continue
			}
		}
		cleaned[k] = v
	}
	return cleaned
}

// zoneBindings tells Marmot which zone the Grafana server this run connected to is.
func zoneBindings(cfg *Config) []pluginsdk.ZoneBinding {
	u, err := url.Parse(cfg.Host)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return []pluginsdk.ZoneBinding{{Provider: providerName, Host: net.JoinHostPort(strings.ToLower(u.Hostname()), port), Zone: cfg.Zone}}
}

// listedDashboard is a dashboard the source lists but whose details could not be read. It is sent by name, since what a run leaves out is taken for removed, and the next run that can read it fills in the rest.
func (d *discovery) listedDashboard(hit searchHit) pluginsdk.Asset {
	name := dashboardName(&dashboardResponse{
		Dashboard: dashboard{Title: hit.Title},
		Meta:      dashboardMeta{FolderUID: hit.FolderUID, FolderTitle: hit.FolderTitle},
	})
	mrnValue := d.assetMRN("Dashboard", name)
	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      "Dashboard",
		Providers: []string{providerName},
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, nil),
	}
}
