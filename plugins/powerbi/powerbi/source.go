// Package powerbi catalogues a Power BI tenant through the admin scanner API (workspaces, semantic models with their tables, columns and measures, reports, dashboards, dataflows, datamarts and the Fabric items a scan returns, with lineage from the warehouses they read) and offers typed tools to read and run semantic model refreshes.
package powerbi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider is the provider of every asset the plugin owns.
const provider = "Power BI"

const (
	defaultScanTimeoutSeconds = 600
	defaultPollInterval       = 2 * time.Second
	requestTimeout            = 2 * time.Minute
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant id.
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "powerbi",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Power BI",
		Description:   "Discover workspaces, semantic models, reports, dashboards and dataflows from Power BI, with lineage from the tables they read",
		Icon:          "powerbi",
		Category:      "bi",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		// A scan is asynchronous: Power BI queues it and the plugin polls until it finishes.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:                       signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Power BI workspace metadata fields"),
			pluginsdk.AssetSchemaOf(SemanticModelFields{}, semanticModelType, "Power BI semantic model metadata fields"),
			pluginsdk.AssetSchemaOf(TableFields{}, tableType, "Power BI semantic model table metadata fields"),
			pluginsdk.AssetSchemaOf(ReportFields{}, reportType, "Power BI report metadata fields"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "Power BI dashboard metadata fields"),
			pluginsdk.AssetSchemaOf(DataflowFields{}, dataflowType, "Power BI dataflow metadata fields"),
			pluginsdk.AssetSchemaOf(DatamartFields{}, datamartType, "Power BI datamart metadata fields"),
		},
	}
}

// signInMethods are the ways to sign in the host offers: Marmot's identity presented to the app registration as a federated credential, or a client secret of it.
func signInMethods() []pluginsdk.SignInMethod {
	fields := []string{"tenant_id", "client_id", "client_secret"}
	return []pluginsdk.SignInMethod{
		pluginsdk.AzureIdentitySignInAt(""),
		{ID: signInSecret, Label: "Client secret", Description: "Paste the app registration's tenant ID, client ID and a client secret.", Fields: fields, Required: fields},
	}
}

// Config for the Power BI plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	// The app registration fields are asked for only without a connection: connected, Marmot signs in for the pipeline and sets AccessToken before every call.
	TenantID     string `json:"tenant_id,omitempty" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com." show_when:"connection:unset"`
	ClientID     string `json:"client_id,omitempty" label:"Client ID" description:"The application (client) ID of the app registration Marmot signs in as. Add it to a security group allowed to use the read-only admin APIs in the Fabric admin portal." show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" label:"Client secret" description:"A client secret of the app registration. Leave it empty to sign in with Marmot's identity through a federated credential instead." sensitive:"true" show_when:"connection:unset"`
	AccessToken  string `json:"access_token,omitempty" group:"Authentication" label:"Access token" description:"An Entra access token for the Power BI service, used in place of the app registration. Marmot sets it before each run when the pipeline is connected to Power BI." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Power BI" stores. It is not a credential: Marmot trades it for an access token and sets AccessToken. The plugin never sends it anywhere, and refuses to run with a Connection but no AccessToken.
	Connection string `json:"connection,omitempty" label:"Power BI connection" description:"Set by Marmot when the pipeline is connected to Power BI." hidden:"true" sensitive:"true"`

	Workspaces                []string `json:"workspaces,omitempty" group:"Discovery" description:"IDs of the workspaces to scan. Leave empty to scan every active workspace in the tenant."`
	IncludePersonalWorkspaces bool     `json:"include_personal_workspaces" group:"Discovery" label:"Personal workspaces" description:"Also scan the personal workspaces of users. Used only when workspaces is empty." default:"false"`
	IncludeTables             bool     `json:"include_tables" group:"Discovery" label:"Semantic model tables" description:"Catalog the tables of each semantic model, with their columns, measures and Power Query expression. When off, the warehouse tables they read feed the semantic model directly." default:"true"`

	ScanTimeoutSeconds int `json:"scan_timeout_seconds,omitempty" group:"Advanced" label:"Scan timeout (seconds)" description:"How long to wait for Power BI to finish scanning each batch of up to 100 workspaces." default:"600" validate:"omitempty,min=30,max=3600"`

	// Tools bounds what tools may change. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds what the plugin's tools may change, on top of what the app registration may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Workspaces []string `json:"workspaces,omitempty" description:"IDs of the workspaces whose semantic models tools may refresh, cancel or reschedule. Empty allows none; reads need no entry here"`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${POWERBI_CLIENT_SECRET}"
tags:
  - "powerbi"
`

// Source implements the Power BI plugin.
type Source struct {
	// loginBase, apiBase and pollInterval stand in for Microsoft's endpoints and the scan poll interval in tests.
	loginBase    string
	apiBase      string
	pollInterval time.Duration
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if _, ok := rawConfig["include_tables"]; !ok {
		config.IncludeTables = true
	}
	if config.ScanTimeoutSeconds == 0 {
		config.ScanTimeoutSeconds = defaultScanTimeoutSeconds
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.check(); err != nil {
		return nil, err
	}
	return config, nil
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// Ways the plugin signs in, in the order signIn picks them.
const (
	signInToken      = "token"
	signInConnection = "connection"
	signInSecret     = "secret"
	signInFederated  = "marmot"
)

var errConnectionNotExchanged = errors.New("this pipeline is connected to Power BI, which this Marmot cannot use; set tenant_id, client_id and client_secret instead")

// signIn says how the config signs in: with an access token Marmot or a person set, through a connection Marmot has not exchanged, with a client secret, or else with Marmot's identity through the app registration's federated credential.
func (c *Config) signIn() string {
	switch {
	case c.AccessToken != "":
		return signInToken
	case c.Connection != "":
		return signInConnection
	case c.ClientSecret != "":
		return signInSecret
	}
	return signInFederated
}

func (c *Config) azureCredentials() *pluginsdk.AzureCredentials {
	return &pluginsdk.AzureCredentials{TenantID: c.TenantID, ClientID: c.ClientID}
}

func (c *Config) check() error {
	if mode := c.signIn(); mode == signInSecret || mode == signInFederated {
		if c.TenantID == "" || c.ClientID == "" {
			return fieldError("client_id", "set tenant_id and client_id, with client_secret or a federated credential that trusts Marmot, or connect the pipeline to Power BI")
		}
		if !tenantPattern.MatchString(c.TenantID) {
			return fieldError("tenant_id", "tenant_id must be the tenant's ID or one of its domains")
		}
		if !uuidPattern.MatchString(c.ClientID) {
			return fieldError("client_id", "client_id must be the application (client) ID, a UUID")
		}
	}
	for _, id := range c.Workspaces {
		if !uuidPattern.MatchString(id) {
			return fieldError("workspaces", fmt.Sprintf("%q is not a workspace ID", id))
		}
	}
	for _, id := range c.Tools.Workspaces {
		if !uuidPattern.MatchString(id) {
			return fieldError("tools.workspaces", fmt.Sprintf("%q is not a workspace ID", id))
		}
	}
	return nil
}

// Validate checks a raw config and returns it.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if config.signIn() == signInFederated {
		// Federate checks the ids and records the audience Marmot mints identity tokens for.
		if err := config.azureCredentials().Federate(rawConfig); err != nil {
			return nil, err
		}
	} else {
		pluginsdk.SetAudience(rawConfig, "")
	}
	return rawConfig, nil
}

// Discover scans the configured workspaces, or every active one, in batches of 100 and catalogues what the scans return. Any failed request or scan fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-powerbi")
	if err != nil {
		return nil, err
	}

	ids := slices.Clone(config.Workspaces)
	for i := range ids {
		ids[i] = strings.ToLower(ids[i])
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		if ids, err = c.listWorkspaces(ctx, config.IncludePersonalWorkspaces); err != nil {
			return nil, err
		}
	}

	poll := s.pollInterval
	if poll == 0 {
		poll = defaultPollInterval
	}
	all := &scanResult{}
	for start := 0; start < len(ids); start += maxScanBatch {
		batch := ids[start:min(start+maxScanBatch, len(ids))]
		result, err := c.scan(ctx, batch, poll, time.Duration(config.ScanTimeoutSeconds)*time.Second)
		if err != nil {
			return nil, err
		}
		all.Workspaces = append(all.Workspaces, result.Workspaces...)
		all.DatasourceInstances = append(all.DatasourceInstances, result.DatasourceInstances...)
	}

	result, err := build(config, all)
	if err != nil {
		return nil, err
	}
	log.Info().Int("workspaces", len(all.Workspaces)).Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Msg("Power BI discovery completed")
	return result, nil
}

func lower(s string) string { return strings.ToLower(s) }

// itemType turns a scan key for Fabric items into an asset type: warehouses becomes Warehouse, SQLAnalyticsEndpoint becomes SQL Analytics Endpoint and KQLDatabase becomes KQL Database.
func itemType(key string) string {
	runes := []rune(key)
	if len(runes) == 0 {
		return ""
	}
	if unicode.IsLower(runes[0]) {
		runes[0] = unicode.ToUpper(runes[0])
		if len(runes) > 1 && runes[len(runes)-1] == 's' {
			runes = runes[:len(runes)-1]
		}
	}
	var b strings.Builder
	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte(' ')
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}
