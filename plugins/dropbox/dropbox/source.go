// Package dropbox catalogues Dropbox through the Dropbox API v2: the folders under the paths a pipeline names and the shared and team folders the account belongs to, and the documents in them, with the text of Markdown, plain text and Dropbox Paper documents as documentation. It offers typed tools to search and read documents in allowed folders, and a trigger for documents that change in watched folders.
package dropbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider names the assets the plugin owns.
const provider = "Dropbox"

const (
	defaultMaxItems = 10000
	// maxTextBytes caps the text kept as a document's documentation, as the Box plugin caps a document's.
	maxTextBytes   = 128 << 10
	requestTimeout = 2 * time.Minute
)

// defaultExtensions are the file types catalogued unless extensions says otherwise: documents people write, not data files, images or media.
var defaultExtensions = []string{"md", "txt", "docx", "pdf", "paper"}

// textExtensions are the file types whose text the plugin can read: Markdown and plain text are downloaded, and Paper documents are exported as Markdown.
var textExtensions = []string{"md", "markdown", "txt", "paper"}

var (
	// folderPathPattern is a folder path from the root of the account: / for the root, or slash-separated names without control characters.
	folderPathPattern = regexp.MustCompile(`^(/|(/[^/\x00-\x1f\x7f]+)+/?)$`)
	extensionPattern  = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
	// fileIDPattern is a Dropbox file or folder ID, such as id:a4ayc_80_OEAAAAAAAAAXw.
	fileIDPattern = regexp.MustCompile(`^id:[A-Za-z0-9_-]{1,128}$`)
	// namespacePattern is a Dropbox namespace or shared folder ID: digits.
	namespacePattern = regexp.MustCompile(`^[0-9]{1,24}$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "dropbox",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Dropbox",
		Description:   "Discover Dropbox folders, shared and team folders and documents, with Markdown, text and Paper documents as documentation",
		Icon:          "dropbox",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// A run lists every named folder and downloads the text of each Markdown, text and Paper document.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:                       signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Dropbox folder metadata fields"),
			pluginsdk.AssetSchemaOf(FileFields{}, fileType, "Dropbox file metadata fields"),
		},
	}
}

// Ways the plugin signs in, in the order signIn picks them.
const (
	signInToken      = "token"
	signInConnection = "connection"
	signInRefresh    = "refresh_token"
)

func signInMethods() []pluginsdk.SignInMethod {
	refresh := []string{"refresh_token", "app_key", "app_secret"}
	return []pluginsdk.SignInMethod{
		{ID: signInRefresh, Label: "Refresh token", Description: "Paste a refresh token and your Dropbox app's key and secret.", Fields: refresh, Required: []string{"refresh_token", "app_key"}, Recommended: 1},
		{ID: signInToken, Label: "Access token", Description: "Paste a Dropbox access token.", Fields: []string{"token"}, Required: []string{"token"}},
	}
}

// Config for the Dropbox plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// The credentials are asked for only without a connection: connected, Marmot sets Token before every call.
	RefreshToken string `json:"refresh_token,omitempty" label:"Refresh token" description:"A refresh token for your Dropbox app, which the plugin trades for a short-lived access token on each run." sensitive:"true" show_when:"connection:unset"`
	AppKey       string `json:"app_key,omitempty" label:"App key" description:"Key of the Dropbox app the refresh token was issued to, from the app's settings in the Dropbox App Console." show_when:"connection:unset"`
	AppSecret    string `json:"app_secret,omitempty" label:"App secret" description:"Secret of the Dropbox app. Leave empty when the refresh token came from a PKCE sign-in." sensitive:"true" show_when:"connection:unset"`
	Token        string `json:"token,omitempty" group:"Authentication" label:"Access token" description:"A Dropbox access token, used in place of a refresh token. Marmot sets it before each run when the pipeline is connected to Dropbox." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Dropbox" stores, through Dropbox's OAuth 2 authorization with PKCE at https://www.dropbox.com/oauth2/authorize, asking for files.metadata.read, files.content.read, sharing.read and account_info.read. It is not a credential: Marmot trades it for an access token and sets Token. The plugin never sends it anywhere, and refuses to run with a Connection but no Token.
	Connection string `json:"connection,omitempty" label:"Dropbox connection" description:"Set by Marmot when the pipeline is connected to Dropbox." hidden:"true" sensitive:"true"`

	Folders []string `json:"folders,omitempty" label:"Folders" description:"Paths of the folders to catalog with everything under them, such as /Finance. / catalogs the whole account."`

	IncludeSharedFolders bool `json:"include_shared_folders" group:"Discovery" label:"Shared and team folders" description:"Also catalog every shared and team folder the account has added to its Dropbox, with everything under it." default:"true"`
	TeamSpace            bool `json:"team_space" group:"Discovery" label:"Team space" description:"For a Dropbox team with a team space, read paths from the root of the team space rather than from the account's own folder." default:"true"`
	IncludeFiles         bool `json:"include_files" group:"Discovery" label:"Documents" description:"Catalog the documents in each folder, not only the folders." default:"true"`
	IncludeMembers       bool `json:"include_members" group:"Discovery" label:"Shared folder members" description:"Record the display names of the people and the names of the groups a shared folder is shared with. Email addresses are never read into the catalog." default:"false"`
	IncludeText          bool `json:"include_text" group:"Discovery" label:"Document text as documentation" description:"Attach the text of each Markdown, plain text and Paper document to it as documentation, up to 128 KiB per document." default:"true" show_when:"include_files:true"`
	IncludeLimited       bool `json:"include_limited" group:"Discovery" label:"Texts of unknown access" description:"Open the texts to search and assistants although Dropbox does not say who may see them. Turn it on when the account sees only what everyone may." default:"false" show_when:"include_text:true"`

	Extensions []string `json:"extensions,omitempty" group:"Discovery" label:"Document types" description:"File extensions of the documents to catalog, such as pdf or md. Leave empty for md, txt, docx, pdf and paper." show_when:"include_files:true"`

	MaxItems int `json:"max_items,omitempty" group:"Advanced" label:"Most items" description:"Stop cataloguing folders and documents after this many in one run. A run that reaches it logs a warning, and what lies beyond is not catalogued." default:"10000" validate:"omitempty,min=1,max=200000"`

	// Tools bounds what tools may read. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may read, on top of what the signed-in account may read. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Folders []string `json:"folders,omitempty" description:"Paths of the folders, with everything under them, that tools may search and read. Empty allows none"`
}

// Example configuration for the plugin
var _ = `
refresh_token: "${DROPBOX_REFRESH_TOKEN}"
app_key: "${DROPBOX_APP_KEY}"
app_secret: "${DROPBOX_APP_SECRET}"
folders:
  - "/Policies"
tags:
  - "dropbox"
`

// Source implements the Dropbox plugin.
type Source struct {
	// apiBase and contentBase stand in for https://api.dropboxapi.com and https://content.dropboxapi.com in tests.
	apiBase     string
	contentBase string
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

// normalisePath turns a configured folder path into the form the API takes: "" for the root, otherwise the path without a trailing slash.
func normalisePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "/" {
		return ""
	}
	return strings.TrimRight(p, "/")
}

func checkFolderPaths(field string, paths []string) error {
	for _, p := range paths {
		if !folderPathPattern.MatchString(strings.TrimSpace(p)) {
			return fieldError(field, fmt.Sprintf("%q is not a folder path; give one such as /Finance, or / for the whole account", p))
		}
	}
	return nil
}

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_shared_folders": &config.IncludeSharedFolders,
		"team_space":             &config.TeamSpace,
		"include_files":          &config.IncludeFiles,
		"include_text":           &config.IncludeText,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxItems == 0 {
		config.MaxItems = defaultMaxItems
	}
	if len(config.Extensions) == 0 {
		config.Extensions = slices.Clone(defaultExtensions)
	}
	for i, ext := range config.Extensions {
		config.Extensions[i] = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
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

var errConnectionNotExchanged = errors.New("this pipeline is connected to Dropbox, which this Marmot cannot use; set a refresh token and app key, or an access token, instead")

// signIn says how the config signs in: with a token Marmot or a person set, through a connection Marmot has not exchanged, or with a refresh token.
func (c *Config) signIn() string {
	switch {
	case c.Token != "":
		return signInToken
	case c.Connection != "":
		return signInConnection
	}
	return signInRefresh
}

func (c *Config) check() error {
	if c.signIn() == signInRefresh && (c.RefreshToken == "" || c.AppKey == "") {
		return fieldError("refresh_token", "set refresh_token and app_key, or an access token, or connect the pipeline to Dropbox")
	}
	if err := checkFolderPaths("folders", c.Folders); err != nil {
		return err
	}
	for _, ext := range c.Extensions {
		if !extensionPattern.MatchString(ext) {
			return fieldError("extensions", fmt.Sprintf("%q is not a file extension", ext))
		}
	}
	return checkFolderPaths("tools.folders", c.Tools.Folders)
}

// Validate checks a raw config and returns it.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover lists the configured folders and the account's shared folders and catalogues them. Any request Dropbox refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// A runner's config for tools needs nothing to catalog, so only a run asks for it.
	if len(config.Folders) == 0 && !config.IncludeSharedFolders {
		return nil, fieldError("folders", "name at least one folder, or catalog the shared and team folders")
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-dropbox")
	if err != nil {
		return nil, err
	}
	d := newDiscovery(config, c)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	result := d.result()
	if d.truncated {
		nameCutShort(ctx, result, cutShort, []string{folderType}, folderType, fileType)
	}
	if d.truncated && pluginsdk.AcceptsNotRead(ctx) {
		for _, mrn := range d.openInside {
			if !slices.ContainsFunc(result.Assets, func(a pluginsdk.Asset) bool { return *a.MRN == mrn }) {
				result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: mrn, Reason: cutShort})
			}
		}
	}
	for _, mrn := range d.unplaced {
		result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: mrn, Reason: "Dropbox listed no shared folder at all, so who may see some of the folders is not known. The account may have lost its access to its shared folders."})
	}
	letGo(ctx, result, d.left)
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Dropbox discovery completed")
	return result, nil
}
