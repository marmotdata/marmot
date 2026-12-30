// Package guru catalogues Guru: the collections a token can read, their folders and the knowledge cards in them, with each card's text as documentation and its verification state as metadata. Collections contain their folders, folders their subfolders and cards, and a card references the cards it links to. Its tools search and read cards, verify and unverify them and replace a card's content in the collections a runner allows, and its trigger reports cards that come to need verification.
package guru

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Guru"

	collectionType = "Collection"
	folderType     = "Folder"
	cardType       = "Card"

	containsEdge   = "CONTAINS"
	referencesEdge = "REFERENCES"

	// defaultMaxCards bounds one run, so a huge workspace cannot page forever.
	defaultMaxCards = 20000
	// maxContentBytes caps the card text kept as documentation, as the Notion, GitBook and Atlassian plugins do.
	maxContentBytes = 128 << 10
	// maxConfigListSize bounds every ID list in the config.
	maxConfigListSize = 500
	// maxNames bounds the verifier names kept on a card.
	maxNames = 50
)

// idChars is the shape of a Guru ID: a UUID, as the API reference gives it, or another short token of letters, digits and dashes.
const idChars = `[A-Za-z0-9-]{1,64}`

var idPattern = regexp.MustCompile(`^` + idChars + `$`)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "guru",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Guru",
		Description:   "Discover collections, folders and knowledge cards from Guru, with card text as documentation and each card's verification state",
		Icon:          "guru",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		// Every folder of every collection is listed with its cards, so a large workspace takes a while.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "Guru collection metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Guru folder metadata fields"),
			pluginsdk.AssetSchemaOf(CardFields{}, cardType, "Guru card metadata fields"),
		},
	}
}

// Config for the Guru plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Username string `json:"username" label:"Username" description:"For a user token, the email address of the Guru user it belongs to. For a collection token, the ID of its collection." validate:"required,max=320"`
	Token    string `json:"token" label:"API token" description:"A Guru user token or collection token, created on the API access page of Guru's Apps and integrations settings. A collection token can read only its collection, and tools need a user token." sensitive:"true" validate:"required"`

	Collections []string `json:"collections,omitempty" label:"Collections" description:"IDs of the Guru collections to catalog. Empty catalogs every collection the token can read."`

	IncludeContent bool `json:"include_content" group:"What to include" label:"Card text as documentation" description:"Attach each card's text, converted to Markdown, to it as documentation, up to 128 KiB." default:"true"`
	IncludeLinks   bool `json:"include_links" group:"What to include" label:"Links between cards" description:"Draw a REFERENCES edge from a card to each catalogued card it links to." default:"true"`
	IncludePeople  bool `json:"include_people" group:"What to include" label:"Owner and verifier names" description:"Record the display names of each card's owner, verifiers and last verifier. Email addresses are never read." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Collections only some may see" description:"Also catalog the collections that are open to neither everyone nor a group of more than half of the workspace. Everyone who can view assets in Marmot then sees them, and the tools and the trigger reach them. Private cards stay out." default:"false"`

	MaxCards int `json:"max_cards,omitempty" group:"Advanced" label:"Most cards" description:"Stop after this many cards in one run." default:"20000" validate:"omitempty,min=1,max=500000"`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may touch, on top of what the token may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Collections       []string `json:"collections,omitempty" label:"Collections to read" description:"IDs of the collections whose cards tools may search and read. Empty allows none"`
	VerifyCollections []string `json:"verify_collections,omitempty" label:"Collections to verify" description:"IDs of the collections whose cards tools may verify and unverify. Empty allows none"`
	EditCollections   []string `json:"edit_collections,omitempty" label:"Collections to edit" description:"IDs of the collections whose cards' content tools may replace. Empty allows none"`
}

// Example configuration for the plugin
var _ = `
username: "docs-bot@example.com"
token: "${GURU_TOKEN}"
collections:
  - "0b7c3f8e-1d2a-4c5b-9e6f-7a8b9c0d1e2f"
tags:
  - "guru"
`

// Source implements the Guru plugin.
type Source struct {
	// baseURL replaces Guru's API address. Only tests set it, to point at a fake.
	baseURL string
	// noSleep skips retry waits in tests.
	noSleep bool
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

func checkIDs(field string, ids []string) error {
	if len(ids) > maxConfigListSize {
		return fieldError(field, fmt.Sprintf("takes at most %d IDs", maxConfigListSize))
	}
	for _, id := range ids {
		if !idPattern.MatchString(id) {
			return fieldError(field, fmt.Sprintf("%q is not a Guru ID", id))
		}
	}
	return nil
}

// loadConfig decodes a raw config, applies the defaults its tags document and checks it. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_content": &config.IncludeContent,
		"include_links":   &config.IncludeLinks,
		"include_people":  &config.IncludePeople,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxCards == 0 {
		config.MaxCards = defaultMaxCards
	}
	config.Username = strings.TrimSpace(config.Username)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if strings.ContainsAny(config.Username, ":\n\r") {
		return nil, fieldError("username", "must not hold a colon or a line break")
	}
	for field, ids := range map[string][]string{
		"collections":              config.Collections,
		"tools.collections":        config.Tools.Collections,
		"tools.verify_collections": config.Tools.VerifyCollections,
		"tools.edit_collections":   config.Tools.EditCollections,
	} {
		if err := checkIDs(field, ids); err != nil {
			return nil, err
		}
	}
	return config, nil
}

// client returns an API client signed in with the config's credentials.
func (s *Source) client(ctx context.Context, config *Config, userAgent string) *client {
	c := newClient(ctx, s.baseURL, config.Username, config.Token, userAgent)
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c
}

// Validate checks a raw config without calling Guru.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the collections, folders and cards the token can read. Any request Guru refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	r := &reader{config: config, client: s.client(ctx, config, "marmot-plugin-guru")}
	if err := r.read(ctx); err != nil {
		return nil, err
	}
	result := r.build()
	var left []leftOut
	for _, id := range slices.Sorted(maps.Keys(r.private)) {
		left = append(left, leftOut{config.AssetMRN(cardType, provider, id), cardType})
	}
	if len(left) > 0 {
		log.Info().Int("cards", len(left)).Msg("Left out cards that Guru does not say everyone in their collection may see")
	}
	takeBack(ctx, result, left, collectionType, folderType)
	if len(r.limited) > 0 {
		log.Info().Int("items", len(r.limited)).Msg("Left out collections that only some people may see, with all that is in them")
	}
	letGo(ctx, result, config, r.limited)
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Guru discovery completed")
	return result, nil
}
