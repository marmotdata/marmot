// Package airtable catalogues the schema of Airtable bases through the Airtable metadata API: each base, its tables with their fields as columns and, optionally, their views, with CONTAINS edges down that hierarchy, REFERENCES edges for linked-record fields and DEPENDS_ON edges, with column lineage, for lookup and rollup fields. Discovery never reads a record. An opt-in preview reads ten records of a table, its tools change table and field descriptions in allowed bases, and its trigger reports when the schema of a watched base changes.
package airtable

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Airtable"
	baseType          = "Base"
	tableType         = "Table"
	viewType          = "View"
	containsEdge      = "CONTAINS"
	referencesEdge    = "REFERENCES"
	dependsOnEdge     = "DEPENDS_ON"
	maxConfigListSize = 500
)

var (
	// baseIDPattern, tableIDPattern and viewIDPattern are the shapes of Airtable's IDs: a three-letter prefix and fourteen letters or digits.
	baseIDPattern  = regexp.MustCompile(`^app[A-Za-z0-9]{14}$`)
	tableIDPattern = regexp.MustCompile(`^tbl[A-Za-z0-9]{14}$`)
	viewIDPattern  = regexp.MustCompile(`^viw[A-Za-z0-9]{14}$`)
)

// Config for the Airtable plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the Airtable connection before every run.
	Token string `json:"token,omitempty" label:"Personal access token" description:"A personal access token from the Airtable builder hub with the schema.bases:read scope and access to the bases to catalog." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Airtable" stores, through Airtable's OAuth authorization with PKCE at https://airtable.com/oauth2/v1/authorize, asking for schema.bases:read, schema.bases:write when tools are allowed and data.records:read only when the preview is on. It is not a credential: Marmot trades it for an OAuth access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Airtable connection" description:"Set by Marmot when the pipeline is connected to Airtable." hidden:"true" sensitive:"true"`

	Bases []string `json:"bases,omitempty" label:"Bases" description:"Only catalog these bases, by ID, the part of a base's URL that starts with app. Leave empty for every base the token can see. Everyone who can view assets in Marmot sees what this account can read, so choose one that sees only what everyone may."`

	IncludeViews bool `json:"include_views" group:"What to include" label:"Views" description:"Catalog each table's views, such as grids, forms and kanbans." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Texts of unknown access" description:"Open the texts to search and assistants although Airtable does not say who may see them. Turn it on when the account sees only what everyone may." default:"false"`

	EnablePreview bool `json:"enable_preview" group:"Data preview" label:"Record preview" description:"Let people preview ten records of a table. Needs the data.records:read scope; discovery never reads records either way." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${AIRTABLE_TOKEN}"
bases:
  - "appA1b2C3d4E5f6G7"
tags:
  - "airtable"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "airtable",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Airtable",
		Description:   "Discover Airtable bases, tables, fields and views, with lineage from linked records, lookups and rollups",
		Icon:          "airtable",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(BaseFields{}, baseType, "Airtable base metadata fields"),
			pluginsdk.AssetSchemaOf(TableFields{}, tableType, "Airtable table metadata fields. Its fields become the table's columns, with their type, description, select choices, linked table and formula"),
			pluginsdk.AssetSchemaOf(ViewFields{}, viewType, "Airtable view metadata fields"),
		},
	}
}

// Source implements the Airtable plugin.
type Source struct {
	// baseURL replaces Airtable's API address. Only tests set it, to point at a fake.
	baseURL string
	// unpaced turns off the spacing between requests. Only tests set it.
	unpaced bool
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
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

// loadConfig decodes, defaults and checks a raw config without calling Airtable. Discovery, preview, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// include_views defaults to true, which a bool's zero value cannot say, so an absent key is what turns it on.
	if _, ok := rawConfig["include_views"]; !ok {
		config.IncludeViews = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if len(config.Bases) > maxConfigListSize {
		return nil, fmt.Errorf("bases takes at most %d IDs", maxConfigListSize)
	}
	for _, id := range config.Bases {
		if !baseIDPattern.MatchString(id) {
			return nil, fmt.Errorf("bases: %q is not an Airtable base ID", id)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Airtable, which this Marmot cannot use; set a personal access token instead")

// credential returns the token to call Airtable with. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Airtable token: set a personal access token, or connect the pipeline to Airtable")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, s.baseURL, token, userAgent)
	if s.unpaced {
		c.interval = 0
	}
	return c, nil
}

// Validate validates the plugin configuration without calling Airtable.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
