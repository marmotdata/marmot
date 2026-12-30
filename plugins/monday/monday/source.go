// Package monday catalogues the structure of monday.com through its GraphQL API: workspaces and the boards in each, with every board's columns as its schema and its groups as metadata, CONTAINS edges from a workspace to its boards, REFERENCES edges for connect boards columns and DEPENDS_ON edges, with column lineage, for mirror columns. Discovery never reads an item, a column value or an update. An opt-in preview reads ten items of a board, its tools create, archive and comment on items and change their status in allowed boards, and its triggers report items created and statuses changed on watched boards.
package monday

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Monday"
	workspaceType     = "Workspace"
	boardType         = "Board"
	containsEdge      = "CONTAINS"
	referencesEdge    = "REFERENCES"
	dependsOnEdge     = "DEPENDS_ON"
	maxConfigListSize = 500
)

var (
	// idPattern is the shape of a monday.com workspace, board, item or user ID: a string of digits.
	idPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
	// columnIDPattern is the shape of a column or group ID, such as status, date4 or topics.
	columnIDPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
)

// Config for the monday.com plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the monday.com connection before every run.
	Token string `json:"token,omitempty" label:"API token" description:"A personal API token from the Developers section of your monday.com profile. It reads what its user can see." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to monday.com" stores, through monday.com's OAuth authorization at https://auth.monday.com/oauth2/authorize, asking for boards:read, workspaces:read and users:read. It is not a credential: Marmot trades it for an OAuth access token and sets Token.
	Connection string `json:"connection,omitempty" label:"monday.com connection" description:"Set by Marmot when the pipeline is connected to monday.com." hidden:"true" sensitive:"true"`

	Workspaces []string `json:"workspaces,omitempty" label:"Workspaces" description:"Only catalog these workspaces, by ID, the number in a workspace's URL. Leave empty for every workspace the token can see."`

	EnablePreview bool `json:"enable_preview" group:"Data preview" label:"Item preview" description:"Let people preview ten items of a board, with the text of each column. Discovery never reads items either way." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${MONDAY_TOKEN}"
workspaces:
  - "1001"
tags:
  - "monday"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "monday",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "monday.com",
		Description:   "Discover monday.com workspaces and boards with their columns and groups, with lineage from connected and mirrored boards",
		Icon:          "monday",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "monday.com workspace metadata fields"),
			pluginsdk.AssetSchemaOf(BoardFields{}, boardType, "monday.com board metadata fields. Its columns become the board's schema, with their type, description, status and dropdown labels and the boards they connect to or mirror"),
		},
	}
}

// Source implements the monday.com plugin.
type Source struct {
	// baseURL replaces monday.com's API address. Only tests set it, to point at a fake.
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

// loadConfig decodes, defaults and checks a raw config without calling monday.com. Discovery, preview, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if len(config.Workspaces) > maxConfigListSize {
		return nil, fmt.Errorf("workspaces takes at most %d IDs", maxConfigListSize)
	}
	for _, id := range config.Workspaces {
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("workspaces: %q is not a monday.com workspace ID", id)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to monday.com, which this Marmot cannot use; set an API token instead")

// credential returns the token to call monday.com with. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no monday.com token: set an API token, or connect the pipeline to monday.com")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, s.baseURL, token, userAgent)
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

// Validate validates the plugin configuration without calling monday.com.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
