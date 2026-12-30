// Package salesforce catalogues a Salesforce org: its objects as tables with their fields as columns, lookup and master-detail relationships as lineage, published Knowledge articles as documents, and reports and dashboards with the objects they read. It answers read-only SOQL queries and previews, its tools count records, read a report and change Cases on the queues a runner allows, and its trigger reports new high-priority Cases on watched queues.
package salesforce

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Salesforce"

	objectType    = "Table"
	documentType  = "Document"
	reportType    = "Report"
	dashboardType = "Dashboard"

	defaultLoginURL        = "https://login.salesforce.com"
	defaultAPIVersion      = "62.0"
	defaultKnowledgeObject = "Knowledge__kav"
	defaultMaxPicklist     = 50
)

// defaultStandardObjects are the standard objects catalogued unless the config names others: the ones a company's customer data lives in. Objects the org does not have are skipped.
var defaultStandardObjects = []string{
	"Account", "Contact", "Lead", "Opportunity", "OpportunityLineItem", "Case", "Campaign", "CampaignMember",
	"Product2", "Pricebook2", "PricebookEntry", "Contract", "Order", "OrderItem", "Quote", "Asset",
}

var (
	// apiNamePattern is the shape of an object or field API name, namespace and suffix included.
	apiNamePattern    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,79}$`)
	apiVersionPattern = regexp.MustCompile(`^[0-9]{2,3}\.0$`)
	// idPattern is a Salesforce record ID, in its 15 or 18 character form.
	idPattern = regexp.MustCompile(`^[A-Za-z0-9]{15}([A-Za-z0-9]{3})?$`)
)

// Config for the Salesforce plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// LoginURL, ClientID, Username, PrivateKey and ClientSecret are asked for only without a connection: connected, Marmot sets AccessToken and InstanceURL before every call.
	LoginURL     string `json:"login_url,omitempty" label:"Login URL" description:"Where to sign in: https://login.salesforce.com, https://test.salesforce.com for a sandbox, or the org's My Domain address, such as https://example.my.salesforce.com. Signing in with a client secret needs the My Domain address." default:"https://login.salesforce.com" show_when:"connection:unset"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Consumer key" description:"Consumer key of the connected app or external client app Marmot signs in through." show_when:"connection:unset"`
	Username     string `json:"username,omitempty" group:"Authentication" label:"Username" description:"Salesforce user the JWT bearer flow signs in as. The user must be pre-authorized for the app. Everyone who can view assets in Marmot sees what this account can read, so choose one that sees only what everyone may." show_when:"connection:unset"`
	PrivateKey   string `json:"private_key,omitempty" group:"Authentication" label:"Private key" description:"PEM private key whose certificate is uploaded to the app, for the JWT bearer flow." sensitive:"true" show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" label:"Consumer secret" description:"Consumer secret of the app, for the client credentials flow, which signs in as the app's run-as user. Everyone who can view assets in Marmot sees what this account can read, so choose one that sees only what everyone may." sensitive:"true" show_when:"connection:unset"`

	// AccessToken and InstanceURL are what Marmot sets from the Salesforce connection before every call; the token response names the org's instance.
	AccessToken string `json:"access_token,omitempty" label:"Access token" description:"Set by Marmot from the Salesforce connection." hidden:"true" sensitive:"true"`
	InstanceURL string `json:"instance_url,omitempty" label:"Instance URL" description:"Set by Marmot from the Salesforce connection." hidden:"true"`
	// Connection is what "Connect to Salesforce" stores. It is not a credential the plugin uses: Marmot trades it for an access token before each call.
	Connection string `json:"connection,omitempty" label:"Salesforce connection" description:"Set by Marmot when the pipeline is connected to Salesforce." hidden:"true" sensitive:"true"`

	StandardObjects      []string `json:"standard_objects,omitempty" group:"Discovery" label:"Standard objects" description:"API names of the standard objects to catalog. Objects the org does not have are skipped." default:"[\"Account\",\"Contact\",\"Lead\",\"Opportunity\",\"OpportunityLineItem\",\"Case\",\"Campaign\",\"CampaignMember\",\"Product2\",\"Pricebook2\",\"PricebookEntry\",\"Contract\",\"Order\",\"OrderItem\",\"Quote\",\"Asset\"]"`
	IncludeCustomObjects bool     `json:"include_custom_objects" group:"Discovery" label:"Custom objects" description:"Catalog every custom object the user can query." default:"true"`
	ExcludeObjects       []string `json:"exclude_objects,omitempty" group:"Discovery" label:"Excluded objects" description:"API names of objects never to catalog."`
	IncludeRelationships bool     `json:"include_relationships" group:"Discovery" label:"Relationships" description:"Record lookup and master-detail relationships between catalogued objects as lineage." default:"true"`
	IncludeRecordTypes   bool     `json:"include_record_types" group:"Discovery" label:"Record types" description:"Record each object's active record types." default:"true"`
	IncludeKnowledge     bool     `json:"include_knowledge" group:"Discovery" label:"Knowledge articles" description:"Catalog the latest published version of each Knowledge article as a document." default:"false"`

	IncludeLimited     bool   `json:"include_limited" group:"Discovery" label:"Texts of unknown access" description:"Open the texts of articles outside the public knowledge base to search and assistants although Salesforce does not say who may see them. Turn it on when the account sees only what everyone may." default:"false"`
	KnowledgeObject    string `json:"knowledge_object,omitempty" group:"Discovery" label:"Knowledge object" description:"API name of the org's Knowledge article version object." default:"Knowledge__kav"`
	KnowledgeBodyField string `json:"knowledge_body_field,omitempty" group:"Discovery" label:"Knowledge body field" description:"API name of the rich text field that holds an article's body. Empty uses the object's first custom rich text field."`
	KnowledgeLanguage  string `json:"knowledge_language,omitempty" group:"Discovery" label:"Knowledge language" description:"Language of the articles to read, such as en_US. An org with more than one Knowledge language must set it."`
	IncludeReports     bool   `json:"include_reports" group:"Discovery" label:"Reports and dashboards" description:"Catalog reports and dashboards, with the objects each report reads. This reads each report and dashboard's description, one request each." default:"false"`

	APIVersion        string `json:"api_version,omitempty" group:"Advanced" label:"API version" description:"REST API version to call." default:"62.0"`
	MaxPicklistValues int    `json:"max_picklist_values,omitempty" group:"Advanced" label:"Most picklist values" description:"Picklist values kept for each field." default:"50" validate:"omitempty,min=1,max=500"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"What tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
login_url: "https://login.salesforce.com"
client_id: "3MVG9...consumer-key"
username: "marmot.integration@example.com"
private_key: "${SALESFORCE_PRIVATE_KEY}"
include_knowledge: true
tags:
  - "salesforce"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "salesforce",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Salesforce",
		Description:   "Discover objects and fields, relationships, Knowledge articles, reports and dashboards from a Salesforce org",
		Icon:          "salesforce",
		Category:      "saas",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ObjectFields{}, objectType, "Salesforce object metadata fields"),
			pluginsdk.AssetSchemaOf(FieldFields{}, "Column", "The per-field values in an object's schema"),
			pluginsdk.AssetSchemaOf(ArticleFields{}, documentType, "Salesforce Knowledge article metadata fields"),
			pluginsdk.AssetSchemaOf(ReportFields{}, reportType, "Salesforce report metadata fields"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "Salesforce dashboard metadata fields"),
		},
	}
}

func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		{
			ID: "jwt", Label: "JWT bearer", Description: "Sign in as a user with a connected app's certificate and private key.",
			Fields: []string{"login_url", "client_id", "username", "private_key"}, Required: []string{"client_id", "username", "private_key"}, Recommended: 1,
		},
		{
			ID: "client_credentials", Label: "Client credentials", Description: "Sign in as an app's run-as user with its consumer key and secret.",
			Fields: []string{"login_url", "client_id", "client_secret"}, Required: []string{"login_url", "client_id", "client_secret"},
		},
	}
}

// Source implements the Salesforce plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// httpClient, when set, replaces the SDK's client, for tests against a TLS fake.
	httpClient *http.Client
	// sleep, when set, replaces waiting between retries. Tests set it.
	sleep func(context.Context, time.Duration) error
	// trustedHost, when set, is accepted as a login and instance host besides Salesforce's own, for tests against a local fake.
	trustedHost string
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// settings is a loaded config with what it implies: how to sign in and the key the JWT bearer flow signs with.
type settings struct {
	*Config
	login *url.URL
	key   *rsa.PrivateKey
	flow  string
}

// Sign-in flows.
const (
	flowConnected         = "connected"
	flowJWT               = "jwt"
	flowClientCredentials = "client_credentials"
)

// errConnectionNotExchanged is returned for a connected config that no Marmot exchanged for a token.
var errConnectionNotExchanged = errors.New("this pipeline is connected to Salesforce, which this Marmot cannot use; sign in with a connected app instead")

// loadConfig decodes, defaults and checks a raw config without calling Salesforce. Discovery, queries, tools and triggers share it, since the host starts a fresh process for each call.
func (s *Source) loadConfig(rawConfig pluginsdk.RawConfig) (*settings, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_custom_objects": &config.IncludeCustomObjects,
		"include_relationships":  &config.IncludeRelationships,
		"include_record_types":   &config.IncludeRecordTypes,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if _, ok := rawConfig["standard_objects"]; !ok {
		config.StandardObjects = slices.Clone(defaultStandardObjects)
	}
	if config.LoginURL == "" {
		config.LoginURL = defaultLoginURL
	}
	if config.APIVersion == "" {
		config.APIVersion = defaultAPIVersion
	}
	if config.KnowledgeObject == "" {
		config.KnowledgeObject = defaultKnowledgeObject
	}
	if config.MaxPicklistValues == 0 {
		config.MaxPicklistValues = defaultMaxPicklist
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !apiVersionPattern.MatchString(config.APIVersion) {
		return nil, fmt.Errorf("api_version: %q is not a REST API version, such as 62.0", config.APIVersion)
	}
	for field, names := range map[string][]string{"standard_objects": config.StandardObjects, "exclude_objects": config.ExcludeObjects} {
		for _, n := range names {
			if !apiNamePattern.MatchString(n) {
				return nil, fmt.Errorf("%s: %q is not an API name", field, n)
			}
		}
	}
	if !apiNamePattern.MatchString(config.KnowledgeObject) || !strings.HasSuffix(config.KnowledgeObject, "__kav") {
		return nil, fmt.Errorf("knowledge_object: %q is not a Knowledge article version object, such as Knowledge__kav", config.KnowledgeObject)
	}
	if config.KnowledgeBodyField != "" && !apiNamePattern.MatchString(config.KnowledgeBodyField) {
		return nil, fmt.Errorf("knowledge_body_field: %q is not an API name", config.KnowledgeBodyField)
	}
	if config.KnowledgeLanguage != "" && !regexp.MustCompile(`^[a-z]{2,3}(_[A-Za-z]{2,4})?$`).MatchString(config.KnowledgeLanguage) {
		return nil, fmt.Errorf("knowledge_language: %q is not a language code, such as en_US", config.KnowledgeLanguage)
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	st := &settings{Config: config}
	if err := s.signIn(st); err != nil {
		return nil, err
	}
	return st, nil
}

// signIn works out how a config signs in and checks its settings.
func (s *Source) signIn(st *settings) error {
	c := st.Config
	if c.AccessToken != "" || c.InstanceURL != "" {
		if c.AccessToken == "" || c.InstanceURL == "" {
			return errors.New("access_token and instance_url are set together, from the Salesforce connection")
		}
		if _, err := s.instanceURL(c.InstanceURL); err != nil {
			return err
		}
		st.flow = flowConnected
		return nil
	}
	if c.Connection != "" {
		return errConnectionNotExchanged
	}
	login, err := s.loginURL(c.LoginURL)
	if err != nil {
		return err
	}
	st.login = login
	switch {
	case c.PrivateKey != "" || c.Username != "":
		if c.ClientID == "" || c.Username == "" || c.PrivateKey == "" {
			return errors.New("the JWT bearer flow needs client_id, username and private_key")
		}
		if c.ClientSecret != "" {
			return errors.New("set either a private key and username or a client secret, not both")
		}
		key, err := parsePrivateKey(c.PrivateKey)
		if err != nil {
			return err
		}
		st.key, st.flow = key, flowJWT
	case c.ClientSecret != "":
		if c.ClientID == "" {
			return errors.New("the client credentials flow needs client_id and client_secret")
		}
		if !s.myDomain(login.Hostname()) {
			return errors.New("login_url: the client credentials flow signs in at the org's My Domain address, such as https://example.my.salesforce.com")
		}
		st.flow = flowClientCredentials
	default:
		return errors.New("no Salesforce credentials: set client_id, username and private_key, or client_id and client_secret, or connect the pipeline to Salesforce")
	}
	return nil
}

// salesforceDomains are the domains Salesforce serves logins and instances from, across its commercial, government and China clouds. A credential is only ever sent to a host under one of them.
var salesforceDomains = []string{"salesforce.com", "force.com", "salesforce.mil", "cloudforce.com", "sfcrmproducts.cn"}

func (s *Source) salesforceHost(host string) bool {
	host = strings.ToLower(host)
	if s.trustedHost != "" && host == s.trustedHost {
		return true
	}
	for _, d := range salesforceDomains {
		if strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func (s *Source) myDomain(host string) bool {
	host = strings.ToLower(host)
	return (s.trustedHost != "" && host == s.trustedHost) || strings.Contains(host, ".my.")
}

// httpsOrigin accepts only the HTTPS origin of a Salesforce host, so a credential is never sent in the clear or to another server.
func (s *Source) httpsOrigin(field, raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || !s.salesforceHost(u.Hostname()) {
		return nil, fmt.Errorf("%s: %q is not the HTTPS address of a Salesforce host", field, raw)
	}
	return &url.URL{Scheme: "https", Host: strings.ToLower(u.Host)}, nil
}

func (s *Source) loginURL(raw string) (*url.URL, error) { return s.httpsOrigin("login_url", raw) }

func (s *Source) instanceURL(raw string) (*url.URL, error) { return s.httpsOrigin("instance_url", raw) }

// Validate validates the plugin configuration without calling Salesforce.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := s.loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

func (s *Source) newAPIClient(ctx context.Context, st *settings, userAgent string) (*client, error) {
	c := newClient(ctx, s, st, userAgent)
	if s.httpClient != nil {
		h := *s.httpClient
		h.Timeout = requestTimeout
		h.CheckRedirect = c.http.CheckRedirect
		c.http = &h
	}
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

// Discover catalogues the org. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	st, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, st, "marmot-plugin-salesforce")
	if err != nil {
		return nil, err
	}
	instance, err := c.instance(ctx)
	if err != nil {
		return nil, err
	}
	b := newBuilder(st.Config, instance)

	global, err := c.describeGlobal(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Salesforce objects: %w", err)
	}
	for _, name := range selectObjects(st.Config, global) {
		d, err := c.describe(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("describing Salesforce object %s: %w", name, err)
		}
		b.addObject(d)
	}
	if st.IncludeRelationships {
		b.linkRelationships()
	}
	if st.IncludeKnowledge {
		if err := b.readKnowledge(ctx, c, global); err != nil {
			return nil, fmt.Errorf("listing Salesforce Knowledge articles: %w", err)
		}
	}
	if st.IncludeReports {
		if err := b.readReports(ctx, c); err != nil {
			return nil, fmt.Errorf("listing Salesforce reports and dashboards: %w", err)
		}
	}

	sayWhoMaySee(b.result, b.config.IncludeLimited, func(mrn string) string {
		if b.public[mrn] {
			return ""
		}
		return closedReason
	})
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Salesforce discovery completed")
	return b.result, nil
}

// selectObjects picks the objects to describe from the org's list, in the order Salesforce returns them: the configured standard objects and, when asked for, every custom object, leaving out what is excluded, hidden or not queryable.
func selectObjects(c *Config, global []globalObject) []string {
	excluded := func(name string) bool {
		return slices.ContainsFunc(c.ExcludeObjects, func(e string) bool { return strings.EqualFold(e, name) })
	}
	var out []string
	for _, o := range global {
		if !o.Queryable || o.DeprecatedAndHidden || o.CustomSetting || !apiNamePattern.MatchString(o.Name) || excluded(o.Name) {
			continue
		}
		standard := slices.ContainsFunc(c.StandardObjects, func(n string) bool { return strings.EqualFold(n, o.Name) })
		custom := c.IncludeCustomObjects && o.Custom && strings.HasSuffix(o.Name, "__c")
		if standard || custom {
			out = append(out, o.Name)
		}
	}
	return out
}
