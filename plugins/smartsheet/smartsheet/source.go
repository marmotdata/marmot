// Package smartsheet catalogues the structure of Smartsheet through its REST API 2.0: workspaces, the folders in them, and the sheets, reports and dashboards they hold, with each sheet's columns as its schema. It draws CONTAINS edges down that hierarchy, DEPENDS_ON edges from the sheets a report reads and from the sheets a sheet's cross-sheet references read, and REFERENCES edges from a dashboard to the sheets and reports its widgets show. Discovery never reads a row, a cell, an attachment, a discussion or a contact. An opt-in preview reads ten rows of a sheet without its contact columns, its tools add and remove the plugin's own rows, change one cell and comment in allowed sheets, and its triggers report rows added and sheets changed on watched sheets.
package smartsheet

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Smartsheet"
	workspaceType     = "Workspace"
	folderType        = "Folder"
	sheetType         = "Sheet"
	reportType        = "Report"
	dashboardType     = "Dashboard"
	containsEdge      = "CONTAINS"
	dependsOnEdge     = "DEPENDS_ON"
	referencesEdge    = "REFERENCES"
	maxConfigListSize = 500
)

// idPattern is the shape of a Smartsheet object ID: a positive whole number.
var idPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// regions maps the region setting to Smartsheet's API address for it.
var regions = map[string]string{
	"us": "https://api.smartsheet.com/2.0",
	"eu": "https://api.smartsheet.eu/2.0",
	"au": "https://api.smartsheet.au/2.0",
}

// Config for the Smartsheet plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the Smartsheet connection before every run.
	Token string `json:"token,omitempty" label:"Access token" description:"A Smartsheet API access token, generated under Apps and integrations in your Smartsheet account. It reads what its user can see." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Smartsheet" stores, through Smartsheet's OAuth authorization at https://app.smartsheet.com/b/authorize with the READ_SHEETS and READ_SIGHTS scopes, plus WRITE_SHEETS when tools are used, and the token endpoint https://api.smartsheet.com/2.0/token. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Smartsheet connection" description:"Set by Marmot when the pipeline is connected to Smartsheet." hidden:"true" sensitive:"true"`

	Region string `json:"region,omitempty" label:"Region" description:"Where your Smartsheet account is hosted: us for smartsheet.com, eu for smartsheet.eu or au for smartsheet.au." default:"us" validate:"omitempty,oneof=us eu au"`

	Workspaces []string `json:"workspaces,omitempty" label:"Workspaces" description:"Only catalog these workspaces, by ID, shown under the workspace's properties in Smartsheet. Leave empty for every workspace the token can reach."`

	IncludeReports    bool `json:"include_reports" group:"What to include" label:"Reports" description:"Catalog reports, with lineage from the sheets they read." default:"true"`
	IncludeDashboards bool `json:"include_dashboards" group:"What to include" label:"Dashboards" description:"Catalog dashboards, with references to the sheets and reports their widgets show." default:"true"`

	EnablePreview bool `json:"enable_preview" group:"Data preview" label:"Row preview" description:"Let people preview ten rows of a sheet. Contact columns are always left out, and discovery never reads rows either way." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${SMARTSHEET_TOKEN}"
region: us
workspaces:
  - "7116448184199044"
tags:
  - "smartsheet"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "smartsheet",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Smartsheet",
		Description:   "Discover Smartsheet workspaces, folders, sheets with their columns, reports and dashboards, with lineage from report sources and cross-sheet references",
		Icon:          "smartsheet",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Smartsheet workspace metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Smartsheet folder metadata fields"),
			pluginsdk.AssetSchemaOf(SheetFields{}, sheetType, "Smartsheet sheet metadata fields. Its columns become the sheet's schema, with their type, options, primary flag, system column type and whether they hold a formula"),
			pluginsdk.AssetSchemaOf(ReportFields{}, reportType, "Smartsheet report metadata fields"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "Smartsheet dashboard metadata fields"),
		},
	}
}

// Source implements the Smartsheet plugin.
type Source struct {
	// baseURL replaces Smartsheet's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// sleep replaces the wait between retries. Only tests set it.
	sleep func(context.Context, time.Duration) error
}

var (
	_ pluginsdk.Source      = (*Source)(nil)
	_ pluginsdk.DataFetcher = (*Source)(nil)
	_ pluginsdk.Toolset     = (*Source)(nil)
	_ pluginsdk.Watcher     = (*Source)(nil)
)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Smartsheet. Discovery, preview, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.Region == "" {
		config.Region = "us"
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	if _, ok := rawConfig["include_reports"]; !ok {
		config.IncludeReports = true
	}
	if _, ok := rawConfig["include_dashboards"]; !ok {
		config.IncludeDashboards = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if _, ok := regions[config.Region]; !ok {
		return nil, fmt.Errorf("region %q is not one of us, eu or au", config.Region)
	}
	if len(config.Workspaces) > maxConfigListSize {
		return nil, fmt.Errorf("workspaces takes at most %d IDs", maxConfigListSize)
	}
	for _, id := range config.Workspaces {
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("workspaces: %q is not a Smartsheet workspace ID", id)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Smartsheet, which this Marmot cannot use; set an access token instead")

// credential returns the token to call Smartsheet with. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Smartsheet token: set an access token, or connect the pipeline to Smartsheet")
}

// newAPIClient returns a client signed in with the config's credential, for the config's region.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	base := s.baseURL
	if base == "" {
		base = regions[config.Region]
	}
	c := newClient(ctx, base, token, userAgent)
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

// Validate validates the plugin configuration without calling Smartsheet.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
