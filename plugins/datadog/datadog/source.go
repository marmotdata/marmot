// Package datadog catalogues a Datadog organization's Software Catalog (services, datastores, queues, systems and APIs), teams, monitors, SLOs, dashboards and notebooks, with catalog dependencies and what each monitor and SLO watches as lineage. Its tools read monitors, events and SLOs, and mute monitors, schedule downtimes and post events for the services a runner allows; its trigger reports monitors that start alerting.
package datadog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider      = "Datadog"
	teamType      = "Team"
	monitorType   = "Monitor"
	sloType       = "SLO"
	dashboardType = "Dashboard"
	notebookType  = "Notebook"

	defaultSite = "datadoghq.com"
	// defaultPageSize is how many objects each list request asks for.
	defaultPageSize = 100
	// maxPages bounds one list, so an API that keeps sending full pages cannot keep a run going for ever.
	maxPages = 5000
)

// site is one Datadog site: where its API answers and where its web app links point.
type site struct {
	api string
	app string
}

var sites = map[string]site{
	"datadoghq.com":     {api: "https://api.datadoghq.com", app: "https://app.datadoghq.com"},
	"us3.datadoghq.com": {api: "https://api.us3.datadoghq.com", app: "https://us3.datadoghq.com"},
	"us5.datadoghq.com": {api: "https://api.us5.datadoghq.com", app: "https://us5.datadoghq.com"},
	"datadoghq.eu":      {api: "https://api.datadoghq.eu", app: "https://app.datadoghq.eu"},
	"ap1.datadoghq.com": {api: "https://api.ap1.datadoghq.com", app: "https://ap1.datadoghq.com"},
	"ap2.datadoghq.com": {api: "https://api.ap2.datadoghq.com", app: "https://ap2.datadoghq.com"},
	"ddog-gov.com":      {api: "https://api.ddog-gov.com", app: "https://app.ddog-gov.com"},
}

// Config for the Datadog plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Site string `json:"site,omitempty" label:"Site" description:"The Datadog site your organization uses, as in the address you sign in at." validate:"omitempty,oneof=datadoghq.com us3.datadoghq.com us5.datadoghq.com datadoghq.eu ap1.datadoghq.com ap2.datadoghq.com ddog-gov.com" default:"datadoghq.com"`
	// APIKey and ApplicationKey are asked for only without a connection.
	APIKey         string `json:"api_key,omitempty" label:"API key" description:"A Datadog API key from Organization Settings." sensitive:"true" show_when:"connection:unset"`
	ApplicationKey string `json:"application_key,omitempty" label:"Application key" description:"An application key, which sets what the plugin may read and change. Scope it to read access to catalog everything; tools that change monitors need monitor and event write scopes." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Datadog" stores. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Datadog connection" description:"Set by Marmot when the pipeline is connected to Datadog." hidden:"true" sensitive:"true"`
	// Token is the OAuth access token Marmot sets from the connection before each call.
	Token string `json:"token,omitempty" label:"Access token" description:"Set by Marmot from the Datadog connection." hidden:"true" sensitive:"true"`

	IncludeCatalog      bool `json:"include_catalog" group:"Discovery" label:"Software Catalog" description:"Catalog services, datastores, queues, systems and APIs from the Software Catalog." default:"true"`
	IncludeDiscovered   bool `json:"include_discovered" group:"Discovery" label:"Discovered services" description:"Include services and dependencies Datadog found in traces, not only those with a definition." default:"true"`
	IncludeDependencies bool `json:"include_dependencies" group:"Discovery" label:"Dependencies" description:"Read Software Catalog relations as lineage between entities." default:"true"`
	IncludeTeams        bool `json:"include_teams" group:"Discovery" label:"Teams" description:"Catalog teams, with the entities each one owns." default:"true"`
	IncludeMonitors     bool `json:"include_monitors" group:"Discovery" label:"Monitors" description:"Catalog monitors, without their current state." default:"true"`
	IncludeSLOs         bool `json:"include_slos" group:"Discovery" label:"SLOs" description:"Catalog service level objectives, without their current status." default:"true"`
	IncludeDashboards   bool `json:"include_dashboards" group:"Discovery" label:"Dashboards" description:"Catalog dashboards." default:"true"`
	IncludeNotebooks    bool `json:"include_notebooks" group:"Discovery" label:"Notebooks" description:"Catalog notebooks, without their cells." default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
site: "datadoghq.com"
api_key: "${DD_API_KEY}"
application_key: "${DD_APP_KEY}"
tags:
  - "datadog"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "datadog",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Datadog",
		Description:   "Discover Software Catalog services, datastores and queues, teams, monitors, SLOs, dashboards and notebooks from Datadog, with service dependencies as lineage",
		Icon:          "datadog",
		Category:      "observability",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(EntityFields{}, "Service", "Datadog Software Catalog entity metadata fields, shared by services, datastores, queues, systems and APIs"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Datadog team metadata fields"),
			pluginsdk.AssetSchemaOf(MonitorFields{}, monitorType, "Datadog monitor metadata fields. The monitor's state is never stored"),
			pluginsdk.AssetSchemaOf(SLOFields{}, sloType, "Datadog SLO metadata fields. The SLO's status and error budget are never stored"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "Datadog dashboard metadata fields"),
			pluginsdk.AssetSchemaOf(NotebookFields{}, notebookType, "Datadog notebook metadata fields"),
		},
	}
}

// Source implements the Datadog plugin.
type Source struct {
	// baseURL replaces the site's API address. Only tests set it, to point at a fake.
	baseURL string
	// pageSize replaces defaultPageSize. Only tests set it, to exercise pagination.
	pageSize int
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Source) size() int {
	if s.pageSize > 0 {
		return s.pageSize
	}
	return defaultPageSize
}

// loadConfig decodes, defaults and checks a raw config without calling Datadog. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.Site == "" {
		config.Site = defaultSite
	}
	// Every include defaults to true, which a bool's zero value cannot say, so an absent key is what turns it on.
	for key, field := range map[string]*bool{
		"include_catalog":      &config.IncludeCatalog,
		"include_discovered":   &config.IncludeDiscovered,
		"include_dependencies": &config.IncludeDependencies,
		"include_teams":        &config.IncludeTeams,
		"include_monitors":     &config.IncludeMonitors,
		"include_slos":         &config.IncludeSLOs,
		"include_dashboards":   &config.IncludeDashboards,
		"include_notebooks":    &config.IncludeNotebooks,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if _, ok := sites[config.Site]; !ok {
		return nil, fmt.Errorf("site: %q is not a Datadog site", config.Site)
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Datadog, which this Marmot cannot use; set an API key and an application key instead")

// credentials returns how to sign requests. A token is the access token Marmot set from a connection; a connection left in the config with no token means this Marmot could not exchange it.
func (c *Config) credentials() (credentials, error) {
	switch {
	case c.Token != "":
		return credentials{accessToken: c.Token}, nil
	case c.Connection != "":
		return credentials{}, errConnectionNotExchanged
	case c.APIKey == "" && c.ApplicationKey == "":
		return credentials{}, errors.New("no Datadog credentials: set an API key and an application key, or connect the pipeline to Datadog")
	case c.APIKey == "":
		return credentials{}, errors.New("api_key: Datadog needs an API key alongside the application key")
	case c.ApplicationKey == "":
		return credentials{}, errors.New("application_key: Datadog needs an application key alongside the API key")
	}
	return credentials{apiKey: c.APIKey, applicationKey: c.ApplicationKey}, nil
}

// newAPIClient returns a client signed in with the config's credentials.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	creds, err := config.credentials()
	if err != nil {
		return nil, err
	}
	base := sites[config.Site].api
	if s.baseURL != "" {
		base = s.baseURL
	}
	return newClient(ctx, base, creds, userAgent), nil
}

// Validate validates the plugin configuration without calling Datadog.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// paging says how one list endpoint pages: the size parameter, the position parameter, and whether the position counts pages rather than items.
type paging struct {
	sizeKey string
	posKey  string
	byPage  bool
}

// readAll reads every page of a list. decode handles one page and returns how many items it held; a short page is the last one.
func (s *Source) readAll(ctx context.Context, c *client, path string, base url.Values, p paging, decode func(raw json.RawMessage) (int, error)) error {
	size := s.size()
	pos := 0
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		for k, v := range base {
			q[k] = v
		}
		q.Set(p.sizeKey, strconv.Itoa(size))
		q.Set(p.posKey, strconv.Itoa(pos))
		var raw json.RawMessage
		if err := c.get(ctx, path, q, &raw); err != nil {
			return err
		}
		n, err := decode(raw)
		if err != nil {
			return err
		}
		if n < size {
			return nil
		}
		if p.byPage {
			pos++
		} else {
			pos += n
		}
	}
	return fmt.Errorf("listing %s: more than %d pages", path, maxPages)
}

// Discover catalogues the organization. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-datadog")
	if err != nil {
		return nil, err
	}
	b := newBuilder(config)

	if config.IncludeTeams {
		if err := s.readTeams(ctx, c, b); err != nil {
			return nil, fmt.Errorf("listing Datadog teams: %w", err)
		}
	}
	if config.IncludeCatalog {
		if err := s.readEntities(ctx, c, b); err != nil {
			return nil, fmt.Errorf("listing Datadog Software Catalog entities: %w", err)
		}
		if config.IncludeDependencies {
			if err := s.readRelations(ctx, c, b); err != nil {
				return nil, fmt.Errorf("listing Datadog Software Catalog relations: %w", err)
			}
		}
	}
	if config.IncludeMonitors {
		if err := s.readMonitors(ctx, c, b); err != nil {
			return nil, fmt.Errorf("listing Datadog monitors: %w", err)
		}
	}
	if config.IncludeSLOs {
		if err := s.readSLOs(ctx, c, b); err != nil {
			return nil, fmt.Errorf("listing Datadog SLOs: %w", err)
		}
	}
	if config.IncludeDashboards {
		if err := s.readDashboards(ctx, c, b); err != nil {
			return nil, fmt.Errorf("listing Datadog dashboards: %w", err)
		}
	}
	if config.IncludeNotebooks {
		if err := s.readNotebooks(ctx, c, b); err != nil {
			return nil, fmt.Errorf("listing Datadog notebooks: %w", err)
		}
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Datadog discovery completed")
	return b.result, nil
}
