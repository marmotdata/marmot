// Package sharepoint catalogues Microsoft 365 through Microsoft Graph: SharePoint sites with their document libraries, folders, files, lists and site pages, OneDrive drives, and Microsoft Teams teams with their channels. It offers typed tools to read files, pages and channel messages, to post to channels and to write Markdown files, and triggers for new files and for channel messages that mention a keyword.
package sharepoint

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Providers of the assets the plugin owns.
const (
	providerSharePoint = "SharePoint"
	providerOneDrive   = "OneDrive"
	providerTeams      = "Microsoft Teams"
)

const (
	defaultMaxFiles = 10000
	maxMaxFiles     = 200000
	// maxContentBytes caps the page content kept as documentation, as the Notion and Atlassian plugins do.
	maxContentBytes = 128 << 10
	requestTimeout  = 2 * time.Minute
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant id.
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	// siteIDPattern is a SharePoint site id as Graph writes it: the host name, the site collection id and the web id.
	siteIDPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?,[0-9a-fA-F-]{36},[0-9a-fA-F-]{36}$`)
	// driveIDPattern and itemIDPattern are the characters Graph uses in drive and drive item ids. Ids are put into request paths, so anything else is refused.
	driveIDPattern = regexp.MustCompile(`^[A-Za-z0-9!_-]{1,128}$`)
	itemIDPattern  = regexp.MustCompile(`^[A-Za-z0-9!_-]{1,128}$`)
	// channelIDPattern is a Teams channel id, such as 19:4a95f7d8db4c4e7fae857bcebe0623e6@thread.tacv2.
	channelIDPattern = regexp.MustCompile(`^19:[A-Za-z0-9_-]{1,128}@thread\.[a-z0-9]{1,16}$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "sharepoint",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Microsoft 365",
		Description:   "Discover SharePoint sites, libraries, files, lists and pages, OneDrive drives and Teams channels, with page content as documentation",
		Icon:          "sharepoint",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// Each site page's content and each list's columns is a request of its own.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:                       signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SiteFields{}, siteType, "SharePoint site metadata fields"),
			pluginsdk.AssetSchemaOf(LibraryFields{}, libraryType, "SharePoint document library or OneDrive metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "SharePoint folder metadata fields"),
			pluginsdk.AssetSchemaOf(FileFields{}, fileType, "SharePoint file metadata fields"),
			pluginsdk.AssetSchemaOf(ListFields{}, listType, "SharePoint list metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "SharePoint site page metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Microsoft Teams team metadata fields"),
			pluginsdk.AssetSchemaOf(ChannelFields{}, channelType, "Microsoft Teams channel metadata fields"),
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

// Config for the Microsoft 365 plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	// The app registration fields are asked for only without a connection: connected, Marmot signs in for the pipeline and sets AccessToken before every call.
	TenantID     string `json:"tenant_id,omitempty" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com." show_when:"connection:unset"`
	ClientID     string `json:"client_id,omitempty" label:"Client ID" description:"The application (client) ID of the app registration Marmot signs in as." show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" label:"Client secret" description:"A client secret of the app registration. Leave it empty to sign in with Marmot's identity through a federated credential instead." sensitive:"true" show_when:"connection:unset"`
	AccessToken  string `json:"access_token,omitempty" group:"Authentication" label:"Access token" description:"An Entra access token for Microsoft Graph, used in place of the app registration. Marmot sets it before each run when the pipeline is connected to Microsoft 365." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Microsoft 365" stores. It is not a credential: Marmot trades it for an access token and sets AccessToken. The plugin never sends it anywhere, and refuses to run with a Connection but no AccessToken.
	Connection string `json:"connection,omitempty" label:"Microsoft 365 connection" description:"Set by Marmot when the pipeline is connected to Microsoft 365." hidden:"true" sensitive:"true"`

	Sites  []string `json:"sites,omitempty" label:"Sites" description:"SharePoint sites to catalog, by URL such as https://contoso.sharepoint.com/sites/Finance or by site ID."`
	Teams  []string `json:"teams,omitempty" label:"Teams" description:"IDs of the Microsoft Teams teams to catalog, with their channels."`
	Drives []string `json:"drives,omitempty" group:"Discovery" label:"Other drives" description:"IDs of other document libraries to catalog. A OneDrive is its owner's alone, so it needs include_limited."`

	IncludeFiles       bool `json:"include_files" group:"Discovery" label:"Folders and files" description:"Catalog the folders and files in each document library." default:"true"`
	IncludeLists       bool `json:"include_lists" group:"Discovery" label:"Lists" description:"Catalog each site's lists, with their columns." default:"true"`
	IncludePages       bool `json:"include_pages" group:"Discovery" label:"Site pages" description:"Catalog each site's pages." default:"true"`
	IncludePageContent bool `json:"include_page_content" group:"Discovery" label:"Page content as documentation" description:"Attach the text of each site page to it as documentation, up to 128 KiB per page." default:"true"`
	IncludeTeamSites   bool `json:"include_team_sites" group:"Discovery" label:"Team sites" description:"Catalog the SharePoint site of each team, where its channel files are kept." default:"true"`
	IncludeOwners      bool `json:"include_owners" group:"Discovery" label:"Owners" description:"Set the owners of teams and group sites from the Microsoft 365 group's owners, and of files, pages and lists from their author." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Content only some may see" description:"Also catalog the libraries, folders, files, lists and pages that only some of a site's people may see, and OneDrives. Everyone who can view assets in Marmot then sees them, and the tools read them. Private and shared channels and unpublished pages stay out."`

	MaxFiles int `json:"max_files,omitempty" group:"Advanced" label:"Most files" description:"Stop listing folders and files after this many in one run. A run that reaches it logs a warning, and what lies beyond is not catalogued." default:"10000" validate:"omitempty,min=1,max=200000"`

	// Tools bounds what tools may change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may change, on top of what the app registration or the signed-in person may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Teams     []string `json:"teams,omitempty" description:"IDs of the teams in whose channels tools may read and post. Empty allows no posts, and reads only in the teams the pipeline catalogs"`
	Libraries []string `json:"libraries,omitempty" label:"Document libraries" description:"IDs of the drives in which tools may read files and write Markdown files. Empty allows no writes, and reads only in the drives the pipeline catalogs"`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${M365_CLIENT_SECRET}"
sites:
  - "https://contoso.sharepoint.com/sites/Finance"
teams:
  - "22222222-2222-2222-2222-222222222222"
tags:
  - "microsoft-365"
`

// Source implements the Microsoft 365 plugin.
type Source struct {
	// loginBase and apiBase stand in for Microsoft's endpoints in tests.
	loginBase string
	apiBase   string
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_files":        &config.IncludeFiles,
		"include_lists":        &config.IncludeLists,
		"include_pages":        &config.IncludePages,
		"include_page_content": &config.IncludePageContent,
		"include_team_sites":   &config.IncludeTeamSites,
		"include_owners":       &config.IncludeOwners,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxFiles == 0 {
		config.MaxFiles = defaultMaxFiles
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

var errConnectionNotExchanged = errors.New("this pipeline is connected to Microsoft 365, which this Marmot cannot use; set tenant_id, client_id and client_secret instead")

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
			return fieldError("client_id", "set tenant_id and client_id, with client_secret or a federated credential that trusts Marmot, or connect the pipeline to Microsoft 365")
		}
		if !tenantPattern.MatchString(c.TenantID) {
			return fieldError("tenant_id", "tenant_id must be the tenant's ID or one of its domains")
		}
		if !uuidPattern.MatchString(c.ClientID) {
			return fieldError("client_id", "client_id must be the application (client) ID, a UUID")
		}
	}
	for _, s := range c.Sites {
		if _, err := siteRef(s); err != nil {
			return fieldError("sites", err.Error())
		}
	}
	for _, id := range c.Teams {
		if !uuidPattern.MatchString(id) {
			return fieldError("teams", fmt.Sprintf("%q is not a team ID", id))
		}
	}
	for _, id := range c.Drives {
		if !driveIDPattern.MatchString(id) {
			return fieldError("drives", fmt.Sprintf("%q is not a drive ID", id))
		}
	}
	for _, id := range c.Tools.Teams {
		if !uuidPattern.MatchString(id) {
			return fieldError("tools.teams", fmt.Sprintf("%q is not a team ID", id))
		}
	}
	for _, id := range c.Tools.Libraries {
		if !driveIDPattern.MatchString(id) {
			return fieldError("tools.libraries", fmt.Sprintf("%q is not a drive ID", id))
		}
	}
	return nil
}

// siteRef turns a configured site, a URL or a site id, into the Graph path that reads it: /sites/{id}, or /sites/{host}:/{path} for a URL.
func siteRef(s string) (string, error) {
	s = strings.TrimSpace(s)
	if siteIDPattern.MatchString(s) {
		return "/sites/" + s, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !tenantPattern.MatchString(u.Hostname()) || u.Port() != "" {
		return "", fmt.Errorf("%q is neither an https site URL nor a site ID", s)
	}
	path := strings.Trim(u.Path, "/")
	if path == "" {
		return "/sites/" + strings.ToLower(u.Hostname()), nil
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("%q is not a site URL", s)
		}
		parts[i] = url.PathEscape(p)
	}
	return "/sites/" + strings.ToLower(u.Hostname()) + ":/" + strings.Join(parts, "/"), nil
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

// Discover reads the configured sites, teams and drives and catalogues them. Any request Graph refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// A runner's config for tools needs nothing to catalog, so only a run asks for it.
	if len(config.Sites) == 0 && len(config.Teams) == 0 && len(config.Drives) == 0 {
		return nil, fieldError("sites", "name at least one site, team or drive to catalog")
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-sharepoint")
	if err != nil {
		return nil, err
	}
	d := newDiscovery(config, c)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	result := d.result()
	if d.truncated {
		nameCutShort(ctx, result, "The pipeline's max_files was reached before every folder was listed. Raise it to read the rest.", []string{libraryType, folderType}, folderType, fileType)
	}
	letGo(ctx, result, d.left)
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Microsoft 365 discovery completed")
	return result, nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}
