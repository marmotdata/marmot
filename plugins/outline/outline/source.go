// Package outline catalogues an Outline knowledge base, cloud or self-hosted: its collections, the published documents in them with their text as documentation, and its groups as teams. Nested documents are linked to their parents and documents to the documents they link to. It offers typed tools to read and search documents and to write in the collections a runner allows, and a trigger for new and changed documents.
package outline

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Outline"
	// cloudURL is Outline's hosted service, the only one "Connect to Outline" signs in to.
	cloudURL = "https://app.getoutline.com"
	// defaultMaxDocuments bounds one run, so a huge workspace cannot page forever.
	defaultMaxDocuments = 10000
	// maxContentBytes caps the document text kept as documentation, as the Notion and Atlassian plugins do.
	maxContentBytes = 128 << 10
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "outline",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Outline",
		Description:   "Discover collections, documents and groups from an Outline knowledge base, with document text as documentation",
		Icon:          "outline",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// Each collection's documents are listed with their text, a page of 100 at a time.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "Outline collection metadata fields"),
			pluginsdk.AssetSchemaOf(DocumentFields{}, documentType, "Outline document metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Outline group metadata fields"),
		},
	}
}

// Config for the Outline plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// URL and APIKey are asked for only without a connection: connected, Marmot signs in to Outline's cloud for the pipeline and sets APIKey to an OAuth access token before every run.
	URL    string `json:"url,omitempty" label:"Outline URL" description:"The address of your Outline, such as https://wiki.example.com for a self-hosted one. Defaults to Outline's cloud." default:"https://app.getoutline.com" show_when:"connection:unset"`
	APIKey string `json:"api_key,omitempty" label:"API key" description:"An Outline API key, created under Settings, API & Apps. A key with the read scope is enough to catalog the workspace." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Outline" stores. It is not a credential: Marmot trades it for an access token and sets APIKey. The plugin never sends it anywhere, and refuses to run with a Connection but no APIKey.
	Connection string `json:"connection,omitempty" label:"Outline connection" description:"Set by Marmot when the pipeline is connected to Outline." hidden:"true" sensitive:"true"`

	Collections []string `json:"collections,omitempty" group:"Discovery" label:"Collections" description:"IDs of the collections to catalog. Empty catalogs every collection open to the whole workspace, and a private one is cataloged only when it is named here."`

	IncludeContent bool `json:"include_content" group:"Discovery" label:"Document text as documentation" description:"Attach each document's text to it as documentation." default:"true"`
	IncludeOwners  bool `json:"include_owners" group:"Discovery" label:"Owners from creators" description:"Set each document's owner to the person who created it, by display name." default:"true"`
	IncludeLinks   bool `json:"include_links" group:"Discovery" label:"Links between documents" description:"Draw a REFERENCES edge from a document to each catalogued document it links to." default:"true"`
	IncludeGroups  bool `json:"include_groups" group:"Discovery" label:"Groups as teams" description:"Catalog the workspace's groups as teams." default:"true"`

	MaxDocuments int `json:"max_documents,omitempty" group:"Advanced" label:"Most documents" description:"Stop after this many documents in one run." default:"10000" validate:"omitempty,min=1,max=200000"`

	// Tools bounds what tools may change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may change, on top of what the API key may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Collections []string `json:"collections,omitempty" description:"IDs of the collections in which tools may create, change, delete and comment on documents. Empty allows none; reads need no entry here"`
}

// Example configuration for the plugin
var _ = `
url: "https://wiki.example.com"
api_key: "${OUTLINE_API_KEY}"
collections:
  - "3f1c2b8e-5d4a-4c1e-9b7f-2a6d8e0c4b91"
tags:
  - "outline"
`

// Source implements the Outline plugin.
type Source struct {
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
	// noSleep skips retry waits in tests.
	noSleep bool
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_content": &config.IncludeContent,
		"include_owners":  &config.IncludeOwners,
		"include_links":   &config.IncludeLinks,
		"include_groups":  &config.IncludeGroups,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxDocuments == 0 {
		config.MaxDocuments = defaultMaxDocuments
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := baseURL(config.URL, config.Connection != "")
	if err != nil {
		return nil, fieldError("url", err.Error())
	}
	config.URL = base
	for _, id := range config.Collections {
		if !uuidPattern.MatchString(id) {
			return nil, fieldError("collections", fmt.Sprintf("%q is not a collection ID", id))
		}
	}
	for _, id := range config.Tools.Collections {
		if !uuidPattern.MatchString(id) {
			return nil, fieldError("tools.collections", fmt.Sprintf("%q is not a collection ID", id))
		}
	}
	return config, nil
}

// baseURL checks a configured Outline address and returns it without a trailing slash or /api. A connected pipeline always uses Outline's cloud, where its connection was made.
func baseURL(raw string, connected bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return cloudURL, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an http or https address", raw)
	}
	path := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api")
	base := u.Scheme + "://" + u.Host + strings.TrimRight(path, "/")
	if connected && base != cloudURL {
		return "", errors.New("a pipeline connected to Outline uses Outline's cloud; remove the connection to catalog " + base + " with an API key")
	}
	return base, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Outline, which this Marmot cannot use; set an API key instead")

// credential returns the token to call Outline with. A connection left in place without a token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	if c.APIKey != "" {
		return c.APIKey, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return "", fieldError("api_key", "set an Outline API key, or connect the pipeline to Outline")
}

func (s *Source) client(config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(config.URL, token, userAgent)
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c, nil
}

// Validate checks a raw config without calling Outline.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the collections, documents and groups the key can read. Any request Outline refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.client(config, "marmot-plugin-outline")
	if err != nil {
		return nil, err
	}
	w := &workspace{config: config, client: c}
	if err := w.read(ctx); err != nil {
		return nil, err
	}
	result := w.build()
	// A document past the limit can't be told from one moved to a private collection, which must go.
	if len(w.private) == 0 {
		nameCutShort(ctx, result, w.cut)
	}
	var left []leftOut
	for _, mrn := range w.private {
		left = append(left, leftOut{mrn, collectionType})
	}
	for _, mrn := range w.unpublished {
		left = append(left, leftOut{mrn, documentType})
	}
	letGo(ctx, result, left)
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Outline discovery completed")
	return result, nil
}
