// Package airbyte discovers workspaces, sources, destinations and connections from Airbyte through its public API, with lineage from the tables a connection reads to the tables it writes, and offers tools to run, cancel, clear, pause and resume syncs.
package airbyte

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider is the exact string every asset carries in Providers and the provider part of every MRN the plugin owns.
const provider = "Airbyte"

// Asset types the plugin owns.
const (
	typeWorkspace   = "Workspace"
	typeSource      = "Source"
	typeDestination = "Destination"
	typePipeline    = "Pipeline"
)

const (
	defaultAPIURL   = "https://api.airbyte.com/v1"
	defaultPageSize = 100
	maxPageSize     = 100
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "airbyte",
		MarmotVersion: ">=0.13.0",
		Name:          "Airbyte",
		Description:   "Discover workspaces, sources, destinations and connections from Airbyte with lineage from the tables each connection reads to the tables it writes",
		Icon:          "airbyte",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, typeWorkspace, "Airbyte workspace metadata fields"),
			pluginsdk.AssetSchemaOf(ConnectorFields{}, typeSource, "Airbyte source metadata fields"),
			pluginsdk.AssetSchemaOf(ConnectorFields{}, typeDestination, "Airbyte destination metadata fields"),
			pluginsdk.AssetSchemaOf(ConnectionFields{}, typePipeline, "Airbyte connection metadata fields"),
		},
	}
}

// Config for the Airbyte plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	APIURL       string `json:"api_url" label:"API URL" description:"The Airbyte public API. Airbyte Cloud is https://api.airbyte.com/v1; a self-managed Airbyte serves it at /api/public/v1 on its own address." default:"https://api.airbyte.com/v1"`
	ClientID     string `json:"client_id,omitempty" label:"Client ID" description:"The client ID of an Airbyte application, which the plugin trades for short-lived access tokens."`
	ClientSecret string `json:"client_secret,omitempty" label:"Client secret" description:"The client secret of the same Airbyte application." sensitive:"true"`

	APIToken string `json:"api_token,omitempty" group:"Authentication" label:"Access token" description:"An access token to send as it is, instead of a client ID and secret. Airbyte Cloud tokens expire after a few minutes, so prefer an application." sensitive:"true"`

	Workspaces           []string `json:"workspaces,omitempty" group:"Discovery" description:"IDs of the workspaces to discover. Empty discovers every workspace the credentials can see."`
	IncludeColumnLineage bool     `json:"include_column_lineage" group:"Discovery" label:"Column lineage" description:"Link source and destination columns for streams that sync only selected fields." default:"true"`

	PageSize int `json:"page_size,omitempty" group:"Advanced" description:"How many objects to ask the API for at a time, from 1 to 100." default:"100" validate:"omitempty,min=1,max=100"`

	// Tools bounds what tools may change. A runner sets it in its own config, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Source is the Airbyte plugin.
type Source struct {
	config *Config
}

// Validate checks a config and sets its defaults.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config
	return rawConfig, nil
}

// parseConfig decodes, defaults and validates a raw config without touching the Source, so tools and watches each work from their own copy.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if strings.TrimSpace(config.APIURL) == "" {
		config.APIURL = defaultAPIURL
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	// Go's zero value for a missing bool is false, so an option documented as defaulting to true is switched on here unless the config sets it.
	if _, ok := rawConfig["include_column_lineage"]; !ok {
		config.IncludeColumnLineage = true
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	base, err := normaliseAPIURL(config.APIURL)
	if err != nil {
		return nil, invalid("api_url", err.Error())
	}
	config.APIURL = base

	application := config.ClientID != "" || config.ClientSecret != ""
	switch {
	case application && config.APIToken != "":
		return nil, invalid("api_token", "give either an access token or a client ID and secret, not both")
	case application && (config.ClientID == "" || config.ClientSecret == ""):
		return nil, invalid("client_secret", "a client ID needs its client secret, and a secret its client ID")
	case !application && config.APIToken == "":
		return nil, invalid("client_id", "give a client ID and secret, or an access token")
	}

	for _, id := range config.Workspaces {
		if !uuidPattern.MatchString(id) {
			return nil, invalid("workspaces", fmt.Sprintf("%q is not a workspace ID", id))
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// normaliseAPIURL accepts an http or https URL with a host and no credentials, query or fragment, and drops a trailing slash.
func normaliseAPIURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("not a URL: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("must start with https:// or http://")
	}
	if u.Host == "" {
		return "", fmt.Errorf("must name a host")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("must not carry credentials, a query or a fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Discover lists the workspaces, sources, destinations and connections the credentials can see.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	c := newClient(ctx, s.config, "marmot-plugin-airbyte")
	snap, err := readSnapshot(ctx, c, s.config)
	if err != nil {
		return nil, err
	}
	assets, lineage := buildDiscovery(s.config, snap)
	log.Info().Int("assets", len(assets)).Int("lineage", len(lineage)).Msg("Airbyte discovery completed")
	return &pluginsdk.DiscoveryResult{Assets: assets, Lineage: lineage}, nil
}

// snapshot is everything one discovery reads from the API.
type snapshot struct {
	workspaces   []workspace
	sources      []connector
	destinations []connector
	connections  []connection
}

// readSnapshot reads every list discovery needs. Any failed read fails the run (R-PLUGIN-8): a connection whose source or destination is missing from the lists, or a configured workspace the credentials cannot see, would otherwise be sent with its lineage cut short.
func readSnapshot(ctx context.Context, c *client, config *Config) (*snapshot, error) {
	var snap snapshot
	var err error
	if snap.workspaces, err = c.listWorkspaces(ctx, config.Workspaces); err != nil {
		return nil, fmt.Errorf("listing workspaces: %w", err)
	}
	seen := make(map[string]bool, len(snap.workspaces))
	for _, w := range snap.workspaces {
		seen[strings.ToLower(w.WorkspaceID)] = true
	}
	for _, id := range config.Workspaces {
		if !seen[strings.ToLower(id)] {
			return nil, fmt.Errorf("workspace %s is not visible to these credentials", id)
		}
	}
	if snap.sources, err = c.listSources(ctx, config.Workspaces); err != nil {
		return nil, fmt.Errorf("listing sources: %w", err)
	}
	if snap.destinations, err = c.listDestinations(ctx, config.Workspaces); err != nil {
		return nil, fmt.Errorf("listing destinations: %w", err)
	}
	if snap.connections, err = c.listConnections(ctx, config.Workspaces); err != nil {
		return nil, fmt.Errorf("listing connections: %w", err)
	}

	sources := index(snap.sources)
	destinations := index(snap.destinations)
	for _, conn := range snap.connections {
		if _, ok := sources[strings.ToLower(conn.SourceID)]; !ok {
			return nil, fmt.Errorf("connection %s reads from source %s, which the API did not list", conn.ConnectionID, conn.SourceID)
		}
		if _, ok := destinations[strings.ToLower(conn.DestinationID)]; !ok {
			return nil, fmt.Errorf("connection %s writes to destination %s, which the API did not list", conn.ConnectionID, conn.DestinationID)
		}
	}
	return &snap, nil
}

func index(list []connector) map[string]connector {
	out := make(map[string]connector, len(list))
	for _, c := range list {
		out[strings.ToLower(c.ID)] = c
	}
	return out
}
