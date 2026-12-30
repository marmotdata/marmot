// Package notion catalogues the pages and databases of a Notion
// workspace: what the integration was given access to, with each page's
// content as documentation and the page hierarchy as CONTAINS edges.
package notion

import (
	"context"
	"errors"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider     = "Notion"
	pageType     = "Page"
	databaseType = "Database"
	// defaultMaxPages bounds one run, so a workspace with a huge task
	// database cannot page forever.
	defaultMaxPages = 5000
	maxMaxPages     = 100000
	// maxContentBytes caps the page content kept as documentation.
	maxContentBytes = 128 << 10
	// contentWorkers is how many page contents are read at once. Notion
	// allows about three requests a second on most plans, and the client
	// waits out a rate limit, so more would only queue.
	contentWorkers = 3
)

// Config for the Notion plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets
	// it from the Notion connection before every run.
	Token string `json:"token,omitempty" label:"Integration secret" description:"The secret of a Notion internal integration that has been added to the pages to catalogue. Everyone who can view assets in Marmot sees what it can read, so add it only to pages everyone may see. A personal access token reads all that its owner may, so search and assistants don't read the texts it brings unless include_limited is on." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Notion" stores. It is not a
	// credential: Marmot trades it for an access token and sets Token. The
	// plugin never sends it to Notion.
	Connection string `json:"connection,omitempty" label:"Notion connection" description:"Set by Marmot when the pipeline is connected to Notion." hidden:"true" sensitive:"true"`

	IncludePages        bool `json:"include_pages" group:"What to include" label:"Pages" description:"Catalogue the pages the integration can read." default:"true"`
	IncludeDatabases    bool `json:"include_databases" group:"What to include" label:"Databases" description:"Catalogue databases, with their properties as metadata." default:"true"`
	IncludeDatabaseRows bool `json:"include_database_rows" group:"What to include" label:"Database rows" description:"Catalogue the pages inside databases too, which suits a wiki but not a task tracker." default:"false"`
	IncludeContent      bool `json:"include_content" group:"What to include" label:"Page content as documentation" description:"Attach each page's content to it as documentation." default:"true"`
	IncludeOwners       bool `json:"include_owners" group:"What to include" label:"Owners from creators" description:"Set each page's and database's owner to the person who created it." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also open the texts that a personal access token reads to search and assistants. It reads everything its owner may see in Notion, and everyone who can view assets in Marmot sees all of it." default:"false"`

	MaxPages int `json:"max_pages,omitempty" group:"Advanced" label:"Most pages" description:"Stop after this many pages in one run." default:"5000" validate:"omitempty,min=1,max=100000"`
}

// Example configuration for the plugin
var _ = `
token: "${NOTION_TOKEN}"
include_database_rows: true
tags:
  - "notion"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "notion",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Notion",
		Description:   "Discover pages and databases from a Notion workspace, with page content as documentation",
		Icon:          "notion",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		// Notion answers about three requests a second, and each page's
		// content is a request of its own.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "Notion page metadata fields"),
			pluginsdk.AssetSchemaOf(DatabaseFields{}, databaseType, "Notion database metadata fields"),
		},
	}
}

// Source implements the Notion plugin.
type Source struct {
	// baseURL is the API root; empty is api.notion.com. Tests point it at
	// a fake.
	baseURL string
}

var _ pluginsdk.Source = (*Source)(nil)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.MaxPages == 0 {
		config.MaxPages = defaultMaxPages
	}
	return config, nil
}

// errConnectionNotExchanged is returned for a connected config that no
// Marmot exchanged for a token.
var errConnectionNotExchanged = errors.New("this pipeline is connected to Notion, which this Marmot cannot use; set an integration secret instead")

// credential returns the token to call Notion with. A connection left in
// place without a token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	if c.Token != "" {
		return c.Token, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Notion integration secret: set token, or connect the pipeline to Notion")
}

// Validate validates the plugin configuration without calling Notion.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the pages and databases the token can read.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(s.baseURL, token)
	chosen, err := chosenOnly(ctx, c, config)
	if err != nil {
		return nil, err
	}

	w := &workspace{config: config, client: c, chosen: chosen}
	if err := w.read(ctx); err != nil {
		return nil, err
	}
	result := w.build(ctx)

	log.Info().
		Int("assets", len(result.Assets)).
		Int("lineage", len(result.Lineage)).
		Int("documentation", len(result.Documentation)).
		Msg("Notion discovery completed")
	return result, nil
}
