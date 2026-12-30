// Package box catalogues Box through the Box Platform API: the enterprise's metadata templates and security classification labels, and the folders and files under the folders a pipeline names, with each file's classification, applied metadata and, for allowed file types, an excerpt of its text as documentation. It offers typed tools to search files and to apply metadata and classifications in allowed folders, and triggers for files uploaded to or classified in watched folders.
package box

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
const provider = "Box"

const (
	defaultMaxItems = 10000
	defaultMaxDepth = 10
	// maxTextBytes caps the text kept as a file's documentation, as the Microsoft 365 plugin caps a page's.
	maxTextBytes   = 128 << 10
	requestTimeout = 2 * time.Minute
)

// defaultTextExtensions are the file types whose text is kept as documentation unless text_extensions says otherwise: documents people write, not data files or images.
var defaultTextExtensions = []string{"docx", "doc", "pdf", "md", "txt", "rtf", "gdoc", "boxnote"}

var (
	// idPattern is a Box folder, file or enterprise ID: digits.
	idPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
	// templateKeyPattern is a metadata template key. Keys are put into request paths, so anything else is refused.
	templateKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	extensionPattern   = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "box",
		MarmotVersion: ">=0.17.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Box",
		Description:   "Discover Box metadata templates, classification labels, folders and documents, with document text as documentation",
		Icon:          "box",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// Each folder's metadata and groups, and each document's metadata and text, is a request of its own.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:                       signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TemplateFields{}, templateType, "Box metadata template metadata fields"),
			pluginsdk.AssetSchemaOf(ClassificationFields{}, classificationType, "Box classification label metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Box folder metadata fields"),
			pluginsdk.AssetSchemaOf(DocumentFields{}, documentType, "Box file metadata fields"),
		},
	}
}

// Ways the plugin signs in, in the order signIn picks them.
const (
	signInToken       = "token"
	signInConnection  = "connection"
	signInCredentials = "client_credentials"
)

func signInMethods() []pluginsdk.SignInMethod {
	ccg := []string{"client_id", "client_secret", "enterprise_id"}
	return []pluginsdk.SignInMethod{
		{ID: signInCredentials, Label: "Client credentials", Description: "Paste a Box Platform app's client ID and secret and your enterprise ID.", Fields: ccg, Required: ccg, Recommended: 1},
		{ID: signInToken, Label: "Developer token", Description: "Paste a developer token or another Box access token.", Fields: []string{"token"}, Required: []string{"token"}},
	}
}

// Config for the Box plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// The credentials are asked for only without a connection: connected, Marmot sets Token before every call.
	ClientID     string `json:"client_id,omitempty" label:"Client ID" description:"Client ID of the Box Platform app that signs in with client credentials." show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" label:"Client secret" description:"Client secret of the Box Platform app." sensitive:"true" show_when:"connection:unset"`
	EnterpriseID string `json:"enterprise_id,omitempty" label:"Enterprise ID" description:"ID of the Box enterprise the app signs in to, shown in the Admin Console under Account and Billing." show_when:"connection:unset"`
	Token        string `json:"token,omitempty" group:"Authentication" label:"Access token" description:"A developer token or another Box access token, used in place of the app's client credentials. Marmot sets it before each run when the pipeline is connected to Box." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Box" stores, through Box's OAuth authorization at https://account.box.com/api/oauth2/authorize. It is not a credential: Marmot trades it for an access token and sets Token. The plugin never sends it anywhere, and refuses to run with a Connection but no Token.
	Connection string `json:"connection,omitempty" label:"Box connection" description:"Set by Marmot when the pipeline is connected to Box." hidden:"true" sensitive:"true"`

	Folders []string `json:"folders,omitempty" label:"Folders" description:"IDs of the folders to catalog with everything under them, from the folder's URL in Box. 0 is the root of the account Marmot signs in as. Everyone who can view assets in Marmot sees what this account can read. Share only folders everyone may see with it."`

	MaxDepth int `json:"max_depth,omitempty" group:"Discovery" label:"Folder depth" description:"How many levels of folders under each named folder to read. 1 reads only what is directly inside it." default:"10" validate:"omitempty,min=1,max=100"`

	IncludeFiles           bool     `json:"include_files" group:"Discovery" label:"Documents" description:"Catalog the files in each folder, not only the folders." default:"true"`
	IncludeTemplates       bool     `json:"include_templates" group:"Discovery" label:"Metadata templates" description:"Catalog the enterprise's metadata templates, with their fields as columns." default:"true"`
	IncludeClassifications bool     `json:"include_classifications" group:"Discovery" label:"Classification labels" description:"Catalog the enterprise's security classification labels." default:"true"`
	IncludeMetadata        bool     `json:"include_metadata" group:"Discovery" label:"Applied metadata" description:"Record the metadata templates applied to each folder and document, and each document's metadata values." default:"true"`
	IncludeGroups          bool     `json:"include_groups" group:"Discovery" label:"Collaborating groups" description:"Record the names of the groups that collaborate on each folder. People who collaborate are never read into the catalog." default:"true"`
	IncludeText            bool     `json:"include_text" group:"Discovery" label:"Document text as documentation" description:"Attach the text Box extracts from each document of an allowed type to it as documentation, up to 128 KiB per document." default:"true" show_when:"include_files:true"`
	TextExtensions         []string `json:"text_extensions,omitempty" group:"Discovery" label:"Document types for text" description:"File extensions whose text is kept, such as pdf or docx. Leave empty for docx, doc, pdf, md, txt, rtf, gdoc and boxnote." show_when:"include_text:true"`

	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Texts of unknown access" description:"Open the texts to search and assistants when Marmot signs in to Box as a person. Turn it on when everyone may see what that person sees." default:"false"`

	MaxItems int `json:"max_items,omitempty" group:"Advanced" label:"Most items" description:"Stop listing folders and documents after this many in one run. A run that reaches it logs a warning, and what lies beyond is not catalogued." default:"10000" validate:"omitempty,min=1,max=200000"`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may touch, on top of what the signed-in account may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Folders   []string `json:"folders,omitempty" description:"IDs of the folders, with everything under them, that tools may search and change. Empty allows none"`
	Templates []string `json:"templates,omitempty" label:"Metadata templates" description:"Keys of the enterprise metadata templates tools may apply and remove. Empty allows none"`
}

// Example configuration for the plugin
var _ = `
client_id: "${BOX_CLIENT_ID}"
client_secret: "${BOX_CLIENT_SECRET}"
enterprise_id: "123456"
folders:
  - "1234567890"
tags:
  - "box"
`

// Source implements the Box plugin.
type Source struct {
	// apiBase stands in for https://api.box.com in tests.
	apiBase string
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
		"include_files":           &config.IncludeFiles,
		"include_templates":       &config.IncludeTemplates,
		"include_classifications": &config.IncludeClassifications,
		"include_metadata":        &config.IncludeMetadata,
		"include_groups":          &config.IncludeGroups,
		"include_text":            &config.IncludeText,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxItems == 0 {
		config.MaxItems = defaultMaxItems
	}
	if config.MaxDepth == 0 {
		config.MaxDepth = defaultMaxDepth
	}
	if len(config.TextExtensions) == 0 {
		config.TextExtensions = slices.Clone(defaultTextExtensions)
	}
	for i, ext := range config.TextExtensions {
		config.TextExtensions[i] = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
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

var errConnectionNotExchanged = errors.New("this pipeline is connected to Box, which this Marmot cannot use; set client_id, client_secret and enterprise_id, or a token, instead")

// signIn says how the config signs in: with a token Marmot or a person set, through a connection Marmot has not exchanged, or with the app's client credentials.
func (c *Config) signIn() string {
	switch {
	case c.Token != "":
		return signInToken
	case c.Connection != "":
		return signInConnection
	}
	return signInCredentials
}

func (c *Config) check() error {
	if c.signIn() == signInCredentials {
		if c.ClientID == "" || c.ClientSecret == "" || c.EnterpriseID == "" {
			return fieldError("client_id", "set client_id, client_secret and enterprise_id, or a token, or connect the pipeline to Box")
		}
		if !idPattern.MatchString(c.EnterpriseID) {
			return fieldError("enterprise_id", "enterprise_id must be the enterprise's numeric ID")
		}
	}
	for _, id := range c.Folders {
		if !idPattern.MatchString(id) {
			return fieldError("folders", fmt.Sprintf("%q is not a folder ID", id))
		}
	}
	for _, ext := range c.TextExtensions {
		if !extensionPattern.MatchString(ext) {
			return fieldError("text_extensions", fmt.Sprintf("%q is not a file extension", ext))
		}
	}
	for _, id := range c.Tools.Folders {
		if !idPattern.MatchString(id) {
			return fieldError("tools.folders", fmt.Sprintf("%q is not a folder ID", id))
		}
	}
	for _, key := range c.Tools.Templates {
		if !templateKeyPattern.MatchString(key) || key == classificationTemplate {
			return fieldError("tools.templates", fmt.Sprintf("%q is not a metadata template key tools can apply", key))
		}
	}
	return nil
}

// Validate checks a raw config and returns it.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover reads the enterprise's templates and classifications and the configured folders and catalogues them. Any request Box refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// A runner's config for tools needs nothing to catalog, so only a run asks for it.
	if len(config.Folders) == 0 && !config.IncludeTemplates && !config.IncludeClassifications {
		return nil, fieldError("folders", "name at least one folder, or catalog the metadata templates or classification labels")
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-box")
	if err != nil {
		return nil, err
	}
	d := newDiscovery(config, c)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	result := d.result()
	sayWhoMaySee(result, config.IncludeLimited, func(string) string {
		// Client credentials sign in as the app's service account, which people share folders with one by one.
		if config.Token == "" {
			return ""
		}
		return closedReason
	})
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Box discovery completed")
	return result, nil
}
