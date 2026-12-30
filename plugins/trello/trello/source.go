// Package trello catalogues the structure of Trello through its REST API: workspaces and the boards in each, with every board's custom fields as its schema and its lists and labels as metadata, and CONTAINS edges from a workspace to its boards. Discovery never reads a card, a comment, an attachment, a checklist or an email address. An opt-in preview reads ten open cards of a board, its tools create, archive, move and comment on cards in allowed boards, and its triggers report cards created and moved on watched boards.
package trello

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Trello"
	workspaceType     = "Workspace"
	boardType         = "Board"
	containsEdge      = "CONTAINS"
	maxConfigListSize = 500
)

var (
	// idPattern is the shape of a Trello object ID: 24 hexadecimal characters.
	idPattern = regexp.MustCompile(`^[0-9a-fA-F]{24}$`)
	// workspaceNamePattern is the shape of a workspace's short name, the part of its URL after /w/.
	workspaceNamePattern = regexp.MustCompile(`^[a-z0-9_]{3,100}$`)
)

// Config for the Trello plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	APIKey string `json:"api_key" label:"API key" description:"The API key of a Trello Power-Up you own, from the Power-Up admin portal." validate:"required"`
	Token  string `json:"token" label:"API token" description:"A token generated for that API key by the Trello user whose boards to catalog. It reads what its user can see." sensitive:"true" validate:"required"`

	Workspaces    []string `json:"workspaces,omitempty" label:"Workspaces" description:"Only catalog these workspaces, by ID or by the short name in the workspace's URL. Leave empty for every workspace the token's user belongs to."`
	IncludeClosed bool     `json:"include_closed" group:"Discovery" label:"Include closed boards" description:"Also catalog boards that are closed, Trello's archived state." default:"false"`
	// IncludeMembers adds board members' display names. Usernames, email addresses and avatars are never kept.
	IncludeMembers bool `json:"include_members" group:"Discovery" label:"Include board members" description:"Keep the display names of each board's members as metadata. Email addresses and usernames are never read." default:"false"`
	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Texts of unknown access" description:"Open the descriptions of workspaces and boards to search and assistants although Trello does not say that everyone may see them. Turn it on when the account sees only what everyone may." default:"false"`

	EnablePreview bool `json:"enable_preview" group:"Data preview" label:"Card preview" description:"Let people preview ten open cards of a board, with their list, labels, due date and custom fields. Discovery never reads cards either way." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
api_key: "${TRELLO_API_KEY}"
token: "${TRELLO_TOKEN}"
workspaces:
  - "dataplatform"
tags:
  - "trello"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "trello",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Trello",
		Description:   "Discover Trello workspaces and boards with their lists, labels and custom fields",
		Icon:          "trello",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Trello workspace metadata fields"),
			pluginsdk.AssetSchemaOf(BoardFields{}, boardType, "Trello board metadata fields. Its custom fields become the board's schema, with their type and the options of a dropdown field"),
		},
	}
}

// Source implements the Trello plugin.
type Source struct {
	// baseURL replaces Trello's API address. Only tests set it, to point at a fake.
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

// loadConfig decodes, defaults and checks a raw config without calling Trello. Discovery, preview, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if len(config.Workspaces) > maxConfigListSize {
		return nil, fmt.Errorf("workspaces takes at most %d entries", maxConfigListSize)
	}
	for _, w := range config.Workspaces {
		if !idPattern.MatchString(w) && !workspaceNamePattern.MatchString(w) {
			return nil, fmt.Errorf("workspaces: %q is neither a Trello workspace ID nor a workspace short name", w)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// newAPIClient returns a client signed in with the config's key and token.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	if config.APIKey == "" || config.Token == "" {
		return nil, errors.New("set both the Trello API key and the token generated for it")
	}
	c := newClient(ctx, s.baseURL, config.APIKey, config.Token, userAgent)
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

// Validate validates the plugin configuration without calling Trello.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
