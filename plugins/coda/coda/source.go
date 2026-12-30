// Package coda catalogues Coda through its REST API v1: the workspaces and folders that hold the docs the token can reach, each doc's pages with their text exported as Markdown documentation, and each doc's tables and views with a table's columns as its schema. Lineage runs down the hierarchy as CONTAINS edges, from a table to each of its views as DEPENDS_ON and from a table to every table its lookup columns point at as REFERENCES. Discovery never reads a row. An opt-in preview reads ten rows of a table, its tools add and change rows in allowed docs, and its trigger reports rows added to watched tables.
package coda

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Coda"
	workspaceType     = "Workspace"
	folderType        = "Folder"
	docType           = "Doc"
	pageType          = "Page"
	tableType         = "Table"
	viewType          = "View"
	containsEdge      = "CONTAINS"
	referencesEdge    = "REFERENCES"
	dependsOnEdge     = "DEPENDS_ON"
	maxConfigListSize = 500
)

// idPattern is the shape of every Coda ID the plugin puts in a path: a doc, workspace, folder, page, table, view, column or row ID, such as AbCDeFGH, ws-1Ab2, grid-pqRst-U or i-tuVwxYz.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Config for the Coda plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is a Coda API token. Coda offers no OAuth authorization a third party can register for its REST API, only these tokens, so there is no "Connect to Coda".
	Token string `json:"token" label:"API token" description:"A Coda API token from the API settings section of your Coda account settings. It reads what its user can see." sensitive:"true" validate:"required"`

	Docs       []string `json:"docs,omitempty" label:"Docs" description:"Only catalog these docs, by ID, the part of a doc's URL after _d. Leave empty for every doc the token can reach."`
	Workspaces []string `json:"workspaces,omitempty" label:"Workspaces" description:"Only catalog docs in these workspaces, by ID, starting with ws-. Leave empty for every workspace."`

	IncludeContent bool `json:"include_content" group:"What to include" label:"Page text as documentation" description:"Export each page's text as Markdown and attach it to the page as documentation, up to 128 KiB a page. Email addresses in the text are removed." default:"true"`
	IncludeViews   bool `json:"include_views" group:"What to include" label:"Views" description:"Catalog each table's views, linked to the table they show." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also catalog the docs that are shared with neither their workspace nor the whole company. Everyone who can view assets in Marmot then sees them, and the tools, the trigger and the preview reach them." default:"false"`

	EnablePreview bool `json:"enable_preview" group:"Data preview" label:"Row preview" description:"Let people preview ten rows of a table, without its person and email columns. Discovery never reads rows either way." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${CODA_API_TOKEN}"
docs:
  - "AbCDeFGH"
tags:
  - "coda"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "coda",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Coda",
		Description:   "Discover Coda docs, pages, tables and views with columns as schema and page text as documentation, with lineage from lookup columns",
		Icon:          "coda",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Coda workspace metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Coda folder metadata fields"),
			pluginsdk.AssetSchemaOf(DocFields{}, docType, "Coda doc metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "Coda page metadata fields. A page's text is its documentation"),
			pluginsdk.AssetSchemaOf(TableFields{}, tableType, "Coda table metadata fields. Its columns become the table's schema, with their format, whether a formula calculates them and the table a lookup column points at"),
			pluginsdk.AssetSchemaOf(ViewFields{}, viewType, "Coda view metadata fields"),
		},
	}
}

// Source implements the Coda plugin.
type Source struct {
	// baseURL replaces Coda's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// sleep replaces every wait: between retries, export polls and mutation polls. Only tests set it.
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

// loadConfig decodes, defaults and checks a raw config without calling Coda. Discovery, preview, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	if _, ok := rawConfig["include_content"]; !ok {
		config.IncludeContent = true
	}
	if _, ok := rawConfig["include_views"]; !ok {
		config.IncludeViews = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	for name, ids := range map[string][]string{"docs": config.Docs, "workspaces": config.Workspaces} {
		if err := checkIDs(name, ids); err != nil {
			return nil, err
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func checkIDs(name string, ids []string) error {
	if len(ids) > maxConfigListSize {
		return fmt.Errorf("%s takes at most %d IDs", name, maxConfigListSize)
	}
	for _, id := range ids {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("%s: %q is not a Coda ID", name, id)
		}
	}
	return nil
}

// newAPIClient returns a client signed in with the config's token.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	if config.Token == "" {
		return nil, errors.New("no Coda API token: set token")
	}
	c := newClient(ctx, s.baseURL, config.Token, userAgent)
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	if s.now != nil {
		c.now = s.now
	}
	return c, nil
}

// Validate validates the plugin configuration without calling Coda.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
