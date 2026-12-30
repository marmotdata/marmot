// Package zendesk catalogues a Zendesk account: brands and their help centers, with categories, sections and published articles from Zendesk Guide, and the configuration of Zendesk Support: groups as teams, the ticket fields and forms as schemas, macros, triggers, automations, SLA policies and views. Tickets are never catalogued. Its tools search articles, read a ticket when a runner allows it, add internal notes, change a ticket's status, priority or group and write draft articles, and its trigger reports new urgent tickets in watched groups.
package zendesk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

const (
	provider = "Zendesk"

	brandType        = "Brand"
	helpCenterType   = "Help Center"
	categoryType     = "Category"
	sectionType      = "Section"
	articleType      = "Article"
	teamType         = "Team"
	ticketSchemaType = "Ticket Schema"
	ticketFormType   = "Ticket Form"
	macroType        = "Macro"
	triggerType      = "Trigger"
	automationType   = "Automation"
	slaPolicyType    = "SLA Policy"
	viewType         = "View"

	zendeskDomain = ".zendesk.com"
)

// subdomainPattern is the shape of a Zendesk subdomain: one DNS label.
var subdomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Config for the Zendesk plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Subdomain string `json:"subdomain" label:"Subdomain" description:"The account's Zendesk subdomain, such as acme for acme.zendesk.com." validate:"required"`
	Email     string `json:"email,omitempty" label:"Email" description:"Email address of the agent the API token signs in as."`
	APIToken  string `json:"api_token,omitempty" label:"API token" description:"A Zendesk API token, from Admin Center under Apps and integrations." sensitive:"true"`

	OAuthToken string `json:"oauth_token,omitempty" group:"Authentication" label:"OAuth access token" description:"An OAuth access token for the account, used in place of an email and API token." sensitive:"true"`

	IncludeHelpCenter  bool     `json:"include_help_center" group:"Discovery" label:"Help centers" description:"Catalog each brand's help center with its categories, sections and published articles." default:"true"`
	IncludeContent     bool     `json:"include_content" group:"Discovery" label:"Article text" description:"Attach each article's text as documentation, up to 128 KiB." default:"true"`
	IncludeOwners      bool     `json:"include_owners" group:"Discovery" label:"Article authors" description:"Make each article's author, by display name, its owner." default:"true"`
	Brands             []string `json:"brands,omitempty" group:"Discovery" label:"Brands" description:"Subdomains or IDs of the brands to catalog. Empty catalogs every brand."`
	IncludeGroups      bool     `json:"include_groups" group:"Discovery" label:"Groups" description:"Catalog agent groups as teams." default:"true"`
	IncludeTicketForms bool     `json:"include_ticket_forms" group:"Discovery" label:"Ticket fields and forms" description:"Catalog the ticket fields as a schema, and each ticket form with its fields." default:"true"`
	IncludeMacros      bool     `json:"include_macros" group:"Discovery" label:"Macros" description:"Catalog shared macros by name, without their actions." default:"true"`
	IncludeTriggers    bool     `json:"include_triggers" group:"Discovery" label:"Triggers" description:"Catalog triggers by name, without their conditions or actions." default:"true"`
	IncludeAutomations bool     `json:"include_automations" group:"Discovery" label:"Automations" description:"Catalog automations by name, without their conditions or actions." default:"true"`
	IncludeSLAPolicies bool     `json:"include_sla_policies" group:"Discovery" label:"SLA policies" description:"Catalog SLA policies with their targets. Needs a plan with SLAs." default:"true"`
	IncludeViews       bool     `json:"include_views" group:"Discovery" label:"Views" description:"Catalog shared views by name, without their conditions." default:"true"`
	IncludeInactive    bool     `json:"include_inactive" group:"Discovery" label:"Inactive items" description:"Also catalog inactive ticket fields, forms, macros, triggers, automations and views." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
subdomain: "acme"
email: "marmot@acme.example"
api_token: "${ZENDESK_API_TOKEN}"
tags:
  - "zendesk"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "zendesk",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Zendesk",
		Description:   "Discover Zendesk help center articles, brands, groups, ticket fields and forms, and the macros, triggers, SLA policies and views that run support, without reading tickets",
		Icon:          "zendesk",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		// Each help center is three paged lists and each kind of configuration one more.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(BrandFields{}, brandType, "Zendesk brand metadata fields"),
			pluginsdk.AssetSchemaOf(HelpCenterFields{}, helpCenterType, "Zendesk help center metadata fields"),
			pluginsdk.AssetSchemaOf(CategoryFields{}, categoryType, "Zendesk help center category metadata fields"),
			pluginsdk.AssetSchemaOf(SectionFields{}, sectionType, "Zendesk help center section metadata fields"),
			pluginsdk.AssetSchemaOf(ArticleFields{}, articleType, "Zendesk help center article metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Zendesk group metadata fields"),
			pluginsdk.AssetSchemaOf(TicketSchemaFields{}, ticketSchemaType, "Zendesk ticket schema metadata fields"),
			pluginsdk.AssetSchemaOf(TicketFormFields{}, ticketFormType, "Zendesk ticket form metadata fields"),
			pluginsdk.AssetSchemaOf(RuleFields{}, macroType, "Zendesk macro metadata fields"),
			pluginsdk.AssetSchemaOf(RuleFields{}, triggerType, "Zendesk trigger metadata fields"),
			pluginsdk.AssetSchemaOf(RuleFields{}, automationType, "Zendesk automation metadata fields"),
			pluginsdk.AssetSchemaOf(SLAPolicyFields{}, slaPolicyType, "Zendesk SLA policy metadata fields"),
			pluginsdk.AssetSchemaOf(RuleFields{}, viewType, "Zendesk view metadata fields"),
		},
	}
}

// Source implements the Zendesk plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// httpClient, when set, replaces the SDK's client, for tests against a TLS fake.
	httpClient *http.Client
	// sleep, when set, replaces waiting between retries. Tests set it.
	sleep func(context.Context, time.Duration) error
	// hostFor, when set, replaces https://<subdomain>.zendesk.com as the address of a subdomain. Tests set it.
	hostFor func(subdomain string) *url.URL
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// account is the Zendesk account a config names: its subdomain and the address of its API.
type account struct {
	subdomain string
	base      *url.URL
}

// subdomainURL is where a subdomain's API is served.
func (s *Source) subdomainURL(sub string) *url.URL {
	if s.hostFor != nil {
		return s.hostFor(sub)
	}
	return &url.URL{Scheme: "https", Host: sub + zendeskDomain}
}

// loadConfig decodes, defaults and checks a raw config without calling Zendesk. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func (s *Source) loadConfig(rawConfig pluginsdk.RawConfig) (*Config, account, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, account{}, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_help_center":  &config.IncludeHelpCenter,
		"include_content":      &config.IncludeContent,
		"include_owners":       &config.IncludeOwners,
		"include_groups":       &config.IncludeGroups,
		"include_ticket_forms": &config.IncludeTicketForms,
		"include_macros":       &config.IncludeMacros,
		"include_triggers":     &config.IncludeTriggers,
		"include_automations":  &config.IncludeAutomations,
		"include_sla_policies": &config.IncludeSLAPolicies,
		"include_views":        &config.IncludeViews,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, account{}, err
	}
	sub := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(config.Subdomain), zendeskDomain))
	if !subdomainPattern.MatchString(sub) {
		return nil, account{}, fmt.Errorf("subdomain: %q is not a Zendesk subdomain, such as acme for acme.zendesk.com", config.Subdomain)
	}
	config.Subdomain = sub
	if _, err := config.credentials(); err != nil {
		return nil, account{}, err
	}
	for _, b := range config.Brands {
		if !subdomainPattern.MatchString(strings.ToLower(b)) {
			return nil, account{}, fmt.Errorf("brands: %q is neither a brand subdomain nor a brand ID", b)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, account{}, err
	}
	return config, account{subdomain: sub, base: s.subdomainURL(sub)}, nil
}

// credentials returns how to sign in: an OAuth access token when one is set, else an email and API token.
func (c *Config) credentials() (credentials, error) {
	switch {
	case c.OAuthToken != "":
		if c.Email != "" || c.APIToken != "" {
			return credentials{}, errors.New("set either an email and API token or an OAuth access token, not both")
		}
		return credentials{oauthToken: c.OAuthToken}, nil
	case c.Email != "" && c.APIToken != "":
		if strings.ContainsAny(c.Email, ":/ \t\r\n") || !strings.Contains(c.Email, "@") {
			return credentials{}, fmt.Errorf("email: %q is not an email address", c.Email)
		}
		return credentials{email: c.Email, apiToken: c.APIToken}, nil
	case c.Email != "" || c.APIToken != "":
		return credentials{}, errors.New("set both email and api_token to sign in with an API token")
	}
	return credentials{}, errors.New("no Zendesk credentials: set an email and API token, or an OAuth access token")
}

func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	creds, err := config.credentials()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, creds, userAgent)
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

// Validate validates the plugin configuration without calling Zendesk.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, _, err := s.loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Zendesk records, holding only the fields the plugin uses.
type (
	brand struct {
		ID              int64   `json:"id"`
		Name            string  `json:"name"`
		Subdomain       string  `json:"subdomain"`
		BrandURL        string  `json:"brand_url"`
		HostMapping     string  `json:"host_mapping"`
		Default         bool    `json:"default"`
		Active          bool    `json:"active"`
		HasHelpCenter   bool    `json:"has_help_center"`
		HelpCenterState string  `json:"help_center_state"`
		TicketFormIDs   []int64 `json:"ticket_form_ids"`
		IsDeleted       bool    `json:"is_deleted"`
	}
	category struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Description  string `json:"description"`
		Locale       string `json:"locale"`
		SourceLocale string `json:"source_locale"`
		HTMLURL      string `json:"html_url"`
	}
	section struct {
		ID              int64  `json:"id"`
		CategoryID      int64  `json:"category_id"`
		ParentSectionID *int64 `json:"parent_section_id"`
		Name            string `json:"name"`
		Description     string `json:"description"`
		Locale          string `json:"locale"`
		SourceLocale    string `json:"source_locale"`
		HTMLURL         string `json:"html_url"`
	}
	article struct {
		ID           int64    `json:"id"`
		SectionID    int64    `json:"section_id"`
		AuthorID     int64    `json:"author_id"`
		Title        string   `json:"title"`
		Body         string   `json:"body"`
		Locale       string   `json:"locale"`
		SourceLocale string   `json:"source_locale"`
		HTMLURL      string   `json:"html_url"`
		Draft        bool     `json:"draft"`
		Promoted     bool     `json:"promoted"`
		LabelNames   []string `json:"label_names"`
		audience
		CreatedAt string `json:"created_at"`
		EditedAt  string `json:"edited_at"`
		UpdatedAt string `json:"updated_at"`
	}
	group struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Default     bool   `json:"default"`
		IsPublic    bool   `json:"is_public"`
		Deleted     bool   `json:"deleted"`
	}
	ticketField struct {
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		Type        string `json:"type"`
		Description string `json:"description"`
		Active      bool   `json:"active"`
		Required    bool   `json:"required"`
	}
	ticketForm struct {
		ID             int64   `json:"id"`
		Name           string  `json:"name"`
		DisplayName    string  `json:"display_name"`
		Active         bool    `json:"active"`
		Default        bool    `json:"default"`
		EndUserVisible bool    `json:"end_user_visible"`
		InAllBrands    bool    `json:"in_all_brands"`
		TicketFieldIDs []int64 `json:"ticket_field_ids"`
	}
	// rule is a macro, trigger, automation or view. Their conditions and actions are not decoded.
	rule struct {
		ID          int64           `json:"id"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		Active      bool            `json:"active"`
		CategoryID  json.RawMessage `json:"category_id"`
		Restriction json.RawMessage `json:"restriction"`
	}
	slaPolicy struct {
		ID            int64  `json:"id"`
		Title         string `json:"title"`
		Description   string `json:"description"`
		PolicyMetrics []struct {
			Priority      string `json:"priority"`
			Metric        string `json:"metric"`
			Target        int64  `json:"target"`
			BusinessHours bool   `json:"business_hours"`
		} `json:"policy_metrics"`
	}
)

// audience is who may read an article.
type audience struct {
	UserSegmentID  json.RawMessage `json:"user_segment_id"`
	UserSegmentIDs []int64         `json:"user_segment_ids"`
}

// untold reports whether Zendesk left out who may read the article.
func (a audience) untold() bool { return len(a.UserSegmentID) == 0 && len(a.UserSegmentIDs) == 0 }

// restricted reports whether an article is limited to a user segment, which it is unless Zendesk says that everyone who opens the help center may read it.
func (a audience) restricted() bool {
	return string(a.UserSegmentID) != "null" || len(a.UserSegmentIDs) > 0
}

// restricted reports whether a macro or view is limited to some agents, which it is unless Zendesk says that it isn't.
func (r rule) restricted() bool { return string(r.Restriction) != "null" }

// helpCenter is what one brand's help center holds.
type helpCenter struct {
	brand      brand
	categories []category
	sections   []section
	articles   []article
}

// helpCenterOn reports whether a brand has a help center people can read: enabled, or restricted to signed-in users.
func helpCenterOn(b brand) bool {
	return b.HasHelpCenter && b.HelpCenterState != "" && b.HelpCenterState != "disabled"
}

// brandURL is where a brand's API and help center are served: the account's own address for the account's subdomain, else the brand's subdomain on zendesk.com. A subdomain that is not one DNS label is refused, so a credential only ever goes to zendesk.com.
func (s *Source) brandURL(acct account, sub string) (*url.URL, error) {
	sub = strings.ToLower(sub)
	if sub == acct.subdomain || sub == "" {
		return acct.base, nil
	}
	if !subdomainPattern.MatchString(sub) {
		return nil, fmt.Errorf("%q is not a Zendesk subdomain", sub)
	}
	return s.subdomainURL(sub), nil
}

// wantedBrand reports whether the config's brand list names a brand, by subdomain or ID; an empty list names every brand.
func (c *Config) wantedBrand(b brand) bool {
	if len(c.Brands) == 0 {
		return true
	}
	for _, want := range c.Brands {
		if strings.EqualFold(want, b.Subdomain) || want == id(b.ID) {
			return true
		}
	}
	return false
}

// Discover catalogues the account. Any read that fails fails the run, so a denied or broken call never sends assets with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, acct, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-zendesk")
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, acct)

	brands, err := listAll[brand](ctx, c, acct.base, "/api/v2/brands", "brands", nil)
	if err != nil {
		return nil, fmt.Errorf("listing Zendesk brands: %w", err)
	}
	var centers []helpCenter
	for _, br := range brands {
		if br.IsDeleted || br.ID == 0 || !config.wantedBrand(br) {
			continue
		}
		b.kept = append(b.kept, br)
		if !config.IncludeHelpCenter || !helpCenterOn(br) {
			continue
		}
		hc, err := s.readHelpCenter(ctx, c, acct, br)
		if err != nil {
			return nil, err
		}
		centers = append(centers, hc)
	}

	names := map[int64]string{}
	if config.IncludeOwners {
		var authors []int64
		for _, hc := range centers {
			for _, a := range hc.articles {
				if !a.Draft && !a.restricted() && a.AuthorID != 0 && !slices.Contains(authors, a.AuthorID) {
					authors = append(authors, a.AuthorID)
				}
			}
		}
		slices.Sort(authors)
		if names, err = c.userNames(ctx, acct.base, authors); err != nil {
			return nil, fmt.Errorf("looking up Zendesk article authors: %w", err)
		}
	}

	for _, br := range b.kept {
		b.addBrand(br)
	}
	for _, hc := range centers {
		b.addHelpCenter(hc, names)
	}

	if err := b.readSupport(ctx, c); err != nil {
		return nil, err
	}

	takeBack(ctx, b.result, b.left, sectionType)

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Zendesk discovery completed")
	return b.result, nil
}

// readHelpCenter reads a brand's categories, sections and articles from the brand's own address, where its help center is served.
func (s *Source) readHelpCenter(ctx context.Context, c *client, acct account, br brand) (helpCenter, error) {
	hc := helpCenter{brand: br}
	base, err := s.brandURL(acct, br.Subdomain)
	if err != nil {
		return hc, fmt.Errorf("brand %d: %w", br.ID, err)
	}
	if hc.categories, err = listAll[category](ctx, c, base, "/api/v2/help_center/categories", "categories", nil); err != nil {
		return hc, fmt.Errorf("listing help center categories of brand %s: %w", oneLine(br.Name), err)
	}
	if hc.sections, err = listAll[section](ctx, c, base, "/api/v2/help_center/sections", "sections", nil); err != nil {
		return hc, fmt.Errorf("listing help center sections of brand %s: %w", oneLine(br.Name), err)
	}
	if hc.articles, err = listAll[article](ctx, c, base, "/api/v2/help_center/articles", "articles", nil); err != nil {
		return hc, fmt.Errorf("listing help center articles of brand %s: %w", oneLine(br.Name), err)
	}
	return hc, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	acct   account
	result *pluginsdk.DiscoveryResult
	kept   []brand
	seen   map[string]bool
	edges  map[string]bool
	left   []leftOut
}

func newBuilder(config *Config, acct account) *builder {
	return &builder{
		config: config,
		acct:   acct,
		result: &pluginsdk.DiscoveryResult{},
		seen:   map[string]bool{},
		edges:  map[string]bool{},
	}
}

// mrn names an asset by its Zendesk ID under the account's subdomain, so a rename keeps the asset and two accounts never share one.
func (b *builder) mrn(assetType string, n int64) string {
	return b.config.AssetMRN(assetType, provider, b.acct.subdomain, id(n))
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func (b *builder) addBrand(br brand) {
	metadata := map[string]any{"brand_id": id(br.ID), "default": br.Default, "active": br.Active}
	putIf(metadata, "subdomain", strings.ToLower(br.Subdomain))
	putIf(metadata, "url", br.BrandURL)
	putIf(metadata, "host_mapping", br.HostMapping)
	putIf(metadata, "help_center_state", br.HelpCenterState)
	b.add(brandType, firstNonEmpty(oneLine(br.Name), id(br.ID)), b.mrn(brandType, br.ID), "", br.BrandURL, metadata, nil)
}

func (b *builder) addHelpCenter(hc helpCenter, names map[int64]string) {
	br := hc.brand
	brandName := firstNonEmpty(oneLine(br.Name), id(br.ID))
	hcMRN := b.mrn(helpCenterType, br.ID)
	link := ""
	if br.BrandURL != "" {
		link = strings.TrimRight(br.BrandURL, "/") + "/hc"
	}
	metadata := map[string]any{"brand_id": id(br.ID), "brand": brandName, "state": br.HelpCenterState}
	putIf(metadata, "url", link)
	b.add(helpCenterType, brandName+" help center", hcMRN, "", link, metadata, nil)
	b.edge(b.mrn(brandType, br.ID), hcMRN, "CONTAINS")

	catName := map[int64]string{}
	for _, cat := range hc.categories {
		if cat.ID == 0 {
			continue
		}
		m := b.mrn(categoryType, cat.ID)
		name := firstNonEmpty(oneLine(cat.Name), id(cat.ID))
		catName[cat.ID] = name
		md := map[string]any{"category_id": id(cat.ID), "brand": brandName}
		putIf(md, "locale", cat.Locale)
		putIf(md, "source_locale", cat.SourceLocale)
		putIf(md, "url", cat.HTMLURL)
		b.add(categoryType, name, m, cat.Description, cat.HTMLURL, md, nil)
		b.edge(hcMRN, m, "CONTAINS")
	}

	secByID := map[int64]section{}
	for _, sec := range hc.sections {
		if sec.ID != 0 {
			secByID[sec.ID] = sec
		}
	}
	for _, sec := range hc.sections {
		if sec.ID == 0 {
			continue
		}
		m := b.mrn(sectionType, sec.ID)
		md := map[string]any{"section_id": id(sec.ID), "category_id": id(sec.CategoryID), "brand": brandName}
		if sec.ParentSectionID != nil && *sec.ParentSectionID != 0 {
			md["parent_section_id"] = id(*sec.ParentSectionID)
		}
		putIf(md, "locale", sec.Locale)
		putIf(md, "source_locale", sec.SourceLocale)
		putIf(md, "url", sec.HTMLURL)
		b.add(sectionType, firstNonEmpty(oneLine(sec.Name), id(sec.ID)), m, sec.Description, sec.HTMLURL, md, nil)
	}
	// Edges once every section is in, so a nested section read before its parent still hangs under it: a nested section under its parent section, a top-level one under its category.
	for _, sec := range hc.sections {
		if sec.ID == 0 {
			continue
		}
		m := b.mrn(sectionType, sec.ID)
		if sec.ParentSectionID != nil {
			if _, ok := secByID[*sec.ParentSectionID]; ok {
				b.edge(b.mrn(sectionType, *sec.ParentSectionID), m, "CONTAINS")
				continue
			}
		}
		if _, ok := catName[sec.CategoryID]; ok {
			b.edge(b.mrn(categoryType, sec.CategoryID), m, "CONTAINS")
		}
	}

	for _, a := range hc.articles {
		// Drafts are work in progress, not published knowledge.
		if a.Draft || a.ID == 0 {
			continue
		}
		m := b.mrn(articleType, a.ID)
		if a.restricted() {
			b.left = append(b.left, leftOut{m, articleType})
			continue
		}
		md := map[string]any{"article_id": id(a.ID), "section_id": id(a.SectionID), "brand": brandName, "promoted": a.Promoted, "visibility": "everyone"}
		if sec, ok := secByID[a.SectionID]; ok {
			putIf(md, "section", oneLine(sec.Name))
			putIf(md, "category", catName[sec.CategoryID])
		}
		putIf(md, "locale", a.Locale)
		putIf(md, "source_locale", a.SourceLocale)
		putIf(md, "created_at", a.CreatedAt)
		putIf(md, "edited_at", a.EditedAt)
		putIf(md, "url", a.HTMLURL)
		var labels []string
		for _, l := range a.LabelNames {
			if l = oneLine(l); l != "" && !slices.Contains(labels, l) {
				labels = append(labels, l)
			}
		}
		if len(labels) > 0 {
			md["labels"] = labels
		}
		if n := names[a.AuthorID]; n != "" {
			md["owner"] = n
			md["owners"] = []string{n}
		}
		text := htmlToText(a.Body)
		if !b.add(articleType, firstNonEmpty(oneLine(a.Title), id(a.ID)), m, excerpt(text), a.HTMLURL, md, labels) {
			continue
		}
		if _, ok := secByID[a.SectionID]; ok {
			b.edge(b.mrn(sectionType, a.SectionID), m, "CONTAINS")
		}
		if b.config.IncludeContent && text != "" {
			b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: m, Content: capText(text, maxDocBytes), Source: provider})
			b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: m, MetricName: openStatistic, Value: 1})
		}
	}
}

// readSupport catalogues the Support configuration the config asks for.
func (b *builder) readSupport(ctx context.Context, c *client) error {
	base := b.acct.base
	if b.config.IncludeGroups {
		groups, err := listAll[group](ctx, c, base, "/api/v2/groups", "groups", nil)
		if err != nil {
			return fmt.Errorf("listing Zendesk groups: %w", err)
		}
		for _, g := range groups {
			if g.Deleted || g.ID == 0 {
				continue
			}
			b.add(teamType, firstNonEmpty(oneLine(g.Name), id(g.ID)), b.mrn(teamType, g.ID), g.Description, "", map[string]any{"group_id": id(g.ID), "default": g.Default, "public": g.IsPublic}, nil)
		}
	}

	if b.config.IncludeTicketForms {
		if err := b.readTicketSchema(ctx, c); err != nil {
			return err
		}
	}

	kinds := []struct {
		on        bool
		path, key string
		assetType string
		// personal marks kinds that can be limited to one agent or some groups; those are left out.
		personal bool
	}{
		{b.config.IncludeMacros, "/api/v2/macros", "macros", macroType, true},
		{b.config.IncludeTriggers, "/api/v2/triggers", "triggers", triggerType, false},
		{b.config.IncludeAutomations, "/api/v2/automations", "automations", automationType, false},
		{b.config.IncludeViews, "/api/v2/views", "views", viewType, true},
	}
	for _, k := range kinds {
		if !k.on {
			continue
		}
		list, err := listAll[rule](ctx, c, base, k.path, k.key, nil)
		if err != nil {
			return fmt.Errorf("listing Zendesk %s: %w", k.key, err)
		}
		for _, r := range list {
			if r.ID == 0 || (!r.Active && !b.config.IncludeInactive) || k.personal && r.restricted() {
				continue
			}
			md := map[string]any{"rule_id": id(r.ID), "active": r.Active}
			if cat := rawID(r.CategoryID); cat != "" {
				md["category_id"] = cat
			}
			b.add(k.assetType, firstNonEmpty(oneLine(r.Title), id(r.ID)), b.mrn(k.assetType, r.ID), r.Description, "", md, nil)
		}
	}

	if b.config.IncludeSLAPolicies {
		var out struct {
			SLAPolicies []slaPolicy `json:"sla_policies"`
		}
		if err := c.get(ctx, endpoint(base, "/api/v2/slas/policies", nil), &out); err != nil {
			return fmt.Errorf("listing Zendesk SLA policies: %w", err)
		}
		for _, p := range out.SLAPolicies {
			if p.ID == 0 {
				continue
			}
			md := map[string]any{"policy_id": id(p.ID)}
			var targets []string
			for _, m := range p.PolicyMetrics {
				hours := "calendar hours"
				if m.BusinessHours {
					hours = "business hours"
				}
				targets = append(targets, fmt.Sprintf("%s %s %d min (%s)", oneLine(m.Priority), oneLine(m.Metric), m.Target, hours))
			}
			if len(targets) > 0 {
				md["targets"] = targets
			}
			b.add(slaPolicyType, firstNonEmpty(oneLine(p.Title), id(p.ID)), b.mrn(slaPolicyType, p.ID), p.Description, "", md, nil)
		}
	}
	return nil
}

// rawID reads an ID Zendesk sends as either a number or a string, such as a trigger's category_id.
func rawID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return oneLine(s)
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil && n != 0 {
		return id(n)
	}
	return ""
}

// readTicketSchema catalogues the ticket fields as one schema asset, and each ticket form with the fields it shows. A brand contains the forms it offers.
func (b *builder) readTicketSchema(ctx context.Context, c *client) error {
	fields, err := listAll[ticketField](ctx, c, b.acct.base, "/api/v2/ticket_fields", "ticket_fields", nil)
	if err != nil {
		return fmt.Errorf("listing Zendesk ticket fields: %w", err)
	}
	byID := map[int64]ticketField{}
	var cols []pluginsdk.Column
	for _, f := range fields {
		if f.ID == 0 || (!f.Active && !b.config.IncludeInactive) {
			continue
		}
		byID[f.ID] = f
		cols = append(cols, column(f))
	}
	schemaMRN := b.config.AssetMRN(ticketSchemaType, provider, b.acct.subdomain, "tickets")
	if b.add(ticketSchemaType, "Tickets", schemaMRN, "The fields of a ticket in this Zendesk account", "", map[string]any{"account": b.acct.subdomain}, nil) {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching ticket fields: %w", err)
		}
	}

	forms, err := listAll[ticketForm](ctx, c, b.acct.base, "/api/v2/ticket_forms", "ticket_forms", nil)
	if err != nil {
		return fmt.Errorf("listing Zendesk ticket forms: %w", err)
	}
	formMRN := map[int64]string{}
	for _, f := range forms {
		if f.ID == 0 || (!f.Active && !b.config.IncludeInactive) {
			continue
		}
		m := b.mrn(ticketFormType, f.ID)
		md := map[string]any{"form_id": id(f.ID), "default": f.Default, "active": f.Active, "end_user_visible": f.EndUserVisible, "in_all_brands": f.InAllBrands}
		putIf(md, "display_name", oneLine(f.DisplayName))
		if !b.add(ticketFormType, firstNonEmpty(oneLine(f.Name), id(f.ID)), m, "", "", md, nil) {
			continue
		}
		var formCols []pluginsdk.Column
		for _, fid := range f.TicketFieldIDs {
			if field, ok := byID[fid]; ok {
				formCols = append(formCols, column(field))
			}
		}
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], formCols); err != nil {
			return fmt.Errorf("attaching the fields of ticket form %d: %w", f.ID, err)
		}
		formMRN[f.ID] = m
	}
	for _, br := range b.kept {
		for _, fid := range br.TicketFormIDs {
			if m, ok := formMRN[fid]; ok {
				b.edge(b.mrn(brandType, br.ID), m, "CONTAINS")
			}
		}
	}
	return nil
}

// column is a ticket field as a schema column: named by its title, typed by its Zendesk field type, required when agents must fill it in.
func column(f ticketField) pluginsdk.Column {
	return pluginsdk.Column{
		Name:        firstNonEmpty(oneLine(f.Title), id(f.ID)),
		DataType:    firstNonEmpty(oneLine(f.Type), "text"),
		Nullable:    !f.Required,
		Description: oneLine(f.Description),
	}
}

// edge records a lineage edge between two assets of this run, once.
func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] || !b.seen[source] || !b.seen[target] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any, labels []string) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	tags := pluginsdk.InterpolateTags(b.config.Tags, metadata)
	for _, l := range labels {
		if !slices.Contains(tags, l) {
			tags = append(tags, l)
		}
	}
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      tags,
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Zendesk", Icon: "zendesk", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
