// Package freshdesk catalogues a Freshdesk account: the knowledge base's solution categories, folders and articles, with article text as documentation, and the configuration behind support: groups as teams, the ticket fields as a schema, products, SLA policies and automation rules. Tickets and contacts are never catalogued. Its tools search articles, edit an article in an allowed folder, add a private note to a ticket and move a ticket between allowed groups, and its trigger reports new tickets in watched groups.
package freshdesk

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

const (
	provider = "Freshdesk"

	categoryType     = "Solution Category"
	folderType       = "Solution Folder"
	articleType      = "Solution Article"
	teamType         = "Team"
	ticketSchemaType = "Ticket Schema"
	productType      = "Product"
	slaPolicyType    = "SLA Policy"
	automationType   = "Automation"

	freshdeskDomain = ".freshdesk.com"

	// maxGroupAgents bounds the agent names kept on a group.
	maxGroupAgents = 50
	// maxChoices bounds the choices kept on a ticket field.
	maxChoices = 50
	// maxFolderDepth bounds how deep nested folders are followed.
	maxFolderDepth = 8
)

// domainPattern is the shape of a Freshdesk account name: one DNS label.
var domainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// digits is the shape of a Freshdesk ID.
var digits = regexp.MustCompile(`^[0-9]{1,20}$`)

// Config for the Freshdesk plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Domain string `json:"domain" label:"Domain" description:"The account's Freshdesk domain, such as acme for acme.freshdesk.com." validate:"required"`
	APIKey string `json:"api_key" label:"API key" description:"A Freshdesk API key, from Profile settings in Freshdesk." sensitive:"true" validate:"required"`

	IncludeSolutions    bool     `json:"include_solutions" group:"Discovery" label:"Knowledge base" description:"Catalog the knowledge base's solution categories, folders and articles." default:"true"`
	Categories          []string `json:"categories,omitempty" group:"Discovery" label:"Solution categories" description:"IDs of the solution categories to catalog. Empty catalogs every category."`
	IncludeContent      bool     `json:"include_content" group:"Discovery" label:"Article text" description:"Attach each article's text as documentation, up to 128 KiB." default:"true"`
	IncludeDrafts       bool     `json:"include_drafts" group:"Discovery" label:"Draft articles" description:"Also catalog draft articles, not only published ones." default:"false"`
	IncludeOwners       bool     `json:"include_owners" group:"Discovery" label:"Article authors" description:"Make each article's author, by display name, its owner." default:"true"`
	IncludeGroups       bool     `json:"include_groups" group:"Discovery" label:"Groups" description:"Catalog agent groups as teams." default:"true"`
	IncludeGroupAgents  bool     `json:"include_group_agents" group:"Discovery" label:"Group agent names" description:"List each group's agents and escalation contact by display name, up to 50 a group." default:"false"`
	IncludeTicketFields bool     `json:"include_ticket_fields" group:"Discovery" label:"Ticket fields" description:"Catalog the ticket fields as a schema, with their types, choices and required flags." default:"true"`
	IncludeProducts     bool     `json:"include_products" group:"Discovery" label:"Products" description:"Catalog products, and the groups each product's mailboxes route to." default:"true"`
	IncludeSLAPolicies  bool     `json:"include_sla_policies" group:"Discovery" label:"SLA policies" description:"Catalog SLA policies with their targets and the groups they apply to." default:"true"`
	IncludeAutomations  bool     `json:"include_automations" group:"Discovery" label:"Automation rules" description:"Catalog automation rules by name and the events they run on, without their conditions or actions." default:"true"`
	IncludeInactive     bool     `json:"include_inactive" group:"Discovery" label:"Inactive items" description:"Also catalog inactive SLA policies and automation rules." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
domain: "acme"
api_key: "${FRESHDESK_API_KEY}"
tags:
  - "freshdesk"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "freshdesk",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Freshdesk",
		Description:   "Discover Freshdesk knowledge base articles, groups, ticket fields, products, SLA policies and automation rules, without reading tickets or contacts",
		Icon:          "freshdesk",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// The knowledge base is one list per category and per folder.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CategoryFields{}, categoryType, "Freshdesk solution category metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Freshdesk solution folder metadata fields"),
			pluginsdk.AssetSchemaOf(ArticleFields{}, articleType, "Freshdesk solution article metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Freshdesk group metadata fields"),
			pluginsdk.AssetSchemaOf(TicketSchemaFields{}, ticketSchemaType, "Freshdesk ticket schema metadata fields. Its columns are the ticket fields, with their type, choices and required flags"),
			pluginsdk.AssetSchemaOf(ProductFields{}, productType, "Freshdesk product metadata fields"),
			pluginsdk.AssetSchemaOf(SLAPolicyFields{}, slaPolicyType, "Freshdesk SLA policy metadata fields"),
			pluginsdk.AssetSchemaOf(AutomationFields{}, automationType, "Freshdesk automation rule metadata fields"),
		},
	}
}

// Source implements the Freshdesk plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// httpClient, when set, replaces the SDK's client, for tests against a TLS fake.
	httpClient *http.Client
	// sleep, when set, replaces waiting between retries. Tests set it.
	sleep func(context.Context, time.Duration) error
	// baseFor, when set, replaces https://<domain>.freshdesk.com as the account's address. Tests set it.
	baseFor func(domain string) *url.URL
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// account is the Freshdesk account a config names: its domain and the address of its API and portal.
type account struct {
	domain string
	base   *url.URL
}

func (s *Source) accountURL(domain string) *url.URL {
	if s.baseFor != nil {
		return s.baseFor(domain)
	}
	return &url.URL{Scheme: "https", Host: domain + freshdeskDomain}
}

// loadConfig decodes, defaults and checks a raw config without calling Freshdesk. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func (s *Source) loadConfig(rawConfig pluginsdk.RawConfig) (*Config, account, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, account{}, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_solutions":     &config.IncludeSolutions,
		"include_content":       &config.IncludeContent,
		"include_owners":        &config.IncludeOwners,
		"include_groups":        &config.IncludeGroups,
		"include_ticket_fields": &config.IncludeTicketFields,
		"include_products":      &config.IncludeProducts,
		"include_sla_policies":  &config.IncludeSLAPolicies,
		"include_automations":   &config.IncludeAutomations,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, account{}, err
	}
	domain := strings.ToLower(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(config.Domain)), freshdeskDomain))
	if !domainPattern.MatchString(domain) {
		return nil, account{}, fmt.Errorf("domain: %q is not a Freshdesk domain, such as acme for acme.freshdesk.com", config.Domain)
	}
	config.Domain = domain
	if strings.ContainsAny(config.APIKey, ": \t\r\n") {
		return nil, account{}, fmt.Errorf("api_key: not a Freshdesk API key")
	}
	for _, c := range config.Categories {
		if !digits.MatchString(c) {
			return nil, account{}, fmt.Errorf("categories: %q is not a Freshdesk ID", c)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, account{}, err
	}
	return config, account{domain: domain, base: s.accountURL(domain)}, nil
}

func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) *client {
	c := newClient(ctx, config.APIKey, userAgent)
	if s.httpClient != nil {
		h := *s.httpClient
		h.Timeout = requestTimeout
		h.CheckRedirect = c.http.CheckRedirect
		c.http = &h
	}
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	c.now = s.clock
	return c
}

// Validate validates the plugin configuration without calling Freshdesk.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, _, err := s.loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Freshdesk records, holding only the fields the plugin uses. What a record carries about people, customers, mail servers or webhook credentials is never decoded.
type (
	category struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	folder struct {
		ID              int64  `json:"id"`
		Name            string `json:"name"`
		Description     string `json:"description"`
		Visibility      int    `json:"visibility"`
		ParentFolderID  *int64 `json:"parent_folder_id"`
		SubFoldersCount int    `json:"sub_folders_count"`
	}
	article struct {
		ID          int64    `json:"id"`
		Type        int      `json:"type"`
		CategoryID  int64    `json:"category_id"`
		FolderID    int64    `json:"folder_id"`
		AgentID     int64    `json:"agent_id"`
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Status      int      `json:"status"`
		Tags        []string `json:"tags"`
		CreatedAt   string   `json:"created_at"`
		UpdatedAt   string   `json:"updated_at"`
	}
	group struct {
		ID             int64           `json:"id"`
		Name           string          `json:"name"`
		Description    string          `json:"description"`
		EscalateTo     json.RawMessage `json:"escalate_to"`
		UnassignedFor  *string         `json:"unassigned_for"`
		AutoTicketAssn *int            `json:"auto_ticket_assign"`
		AgentIDs       []int64         `json:"agent_ids"`
	}
	agent struct {
		ID      int64 `json:"id"`
		Contact struct {
			Name string `json:"name"`
		} `json:"contact"`
	}
	ticketField struct {
		ID                   int64           `json:"id"`
		Name                 string          `json:"name"`
		Label                string          `json:"label"`
		Description          string          `json:"description"`
		Type                 string          `json:"type"`
		Position             int             `json:"position"`
		RequiredForAgents    bool            `json:"required_for_agents"`
		RequiredForCustomers bool            `json:"required_for_customers"`
		RequiredForClosure   bool            `json:"required_for_closure"`
		Choices              json.RawMessage `json:"choices"`
	}
	product struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	mailbox struct {
		ProductID *int64 `json:"product_id"`
		GroupID   *int64 `json:"group_id"`
	}
	slaTarget struct {
		RespondWithin int64 `json:"respond_within"`
		ResolveWithin int64 `json:"resolve_within"`
		BusinessHours bool  `json:"business_hours"`
	}
	slaPolicy struct {
		ID           int64                `json:"id"`
		Name         string               `json:"name"`
		Description  string               `json:"description"`
		Active       bool                 `json:"active"`
		IsDefault    bool                 `json:"is_default"`
		SLATarget    map[string]slaTarget `json:"sla_target"`
		ApplicableTo struct {
			GroupIDs []int64 `json:"group_ids"`
		} `json:"applicable_to"`
	}
	// rule is an automation rule. Its conditions, actions and performer are not decoded, and of its events only the field names.
	rule struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Active bool   `json:"active"`
		Events []struct {
			FieldName string `json:"field_name"`
		} `json:"events"`
	}
)

// Folder visibility, as Freshdesk numbers it. A folder for some companies, contacts or bots alone, or with a number that isn't here, is left out with everything in it.
var visibilityNames = map[int]string{1: "all_users", 2: "logged_in_users", 3: "agents"}

// Automatic ticket assignment, as Freshdesk numbers it.
var assignmentNames = map[int]string{0: "disabled", 1: "round_robin", 2: "skill_based_round_robin", 3: "load_based_round_robin", 12: "omniroute"}

// Automation rule kinds, by automation_type_id.
var automationKinds = []struct {
	id   int
	kind string
}{{1, "ticket_creation"}, {4, "ticket_updates"}, {3, "hourly_triggers"}}

// SLA priorities, most urgent first.
var slaPriorities = []struct{ key, name string }{{"priority_4", "urgent"}, {"priority_3", "high"}, {"priority_2", "medium"}, {"priority_1", "low"}}

// open reports whether everyone, everyone signed in or every agent may see the folder.
func (f *folder) open() bool { return visibilityNames[f.Visibility] != "" }

const (
	articleDraft     = 1
	articlePublished = 2
)

// knowledgeBase is what the knowledge base holds.
type knowledgeBase struct {
	categories []category
	// folders lists each category's folders, nested ones after their parent, with the category each is in.
	folders  []placedFolder
	articles []article
	// leftOut are the IDs of the folders that only some may see.
	leftOut []int64
}

type placedFolder struct {
	folder
	categoryID int64
	parentID   int64
}

// Discover catalogues the account. Any read that fails fails the run, so a denied or broken call never sends assets with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, acct, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.newAPIClient(ctx, config, "marmot-plugin-freshdesk")
	b := newBuilder(config, acct)

	var kb knowledgeBase
	if config.IncludeSolutions {
		if kb, err = readKnowledgeBase(ctx, c, acct, config); err != nil {
			return nil, err
		}
	}

	var groups []group
	if config.IncludeGroups {
		if groups, err = listAll[group](ctx, c, acct.base, "/api/v2/groups", "", nil, true); err != nil {
			return nil, fmt.Errorf("listing Freshdesk groups: %w", err)
		}
		if config.IncludeGroupAgents {
			for i, g := range groups {
				// The group list leaves out agent_ids, which only a group's own record carries.
				var one group
				if err := c.get(ctx, endpoint(acct.base, "/api/v2/groups/"+id(g.ID), nil), &one); err != nil {
					return nil, fmt.Errorf("reading Freshdesk group %d: %w", g.ID, err)
				}
				groups[i].AgentIDs = one.AgentIDs
			}
		}
	}

	names := map[int64]string{}
	if needAgentNames(config, kb, groups) {
		agents, err := listAll[agent](ctx, c, acct.base, "/api/v2/agents", "", nil, true)
		if err != nil {
			return nil, fmt.Errorf("listing Freshdesk agents for their names: %w", err)
		}
		for _, a := range agents {
			if n := oneLine(a.Contact.Name); a.ID != 0 && n != "" {
				names[a.ID] = n
			}
		}
	}

	if len(kb.leftOut) > 0 {
		log.Info().Int("folders", len(kb.leftOut)).Msg("Left out solution folders that only some companies, contacts or bots may see")
	}
	b.addKnowledgeBase(kb, names)
	for _, g := range groups {
		b.addGroup(g, names)
	}
	if err := b.readSupport(ctx, c); err != nil {
		return nil, err
	}

	left := make([]leftOut, 0, len(kb.leftOut))
	for _, f := range kb.leftOut {
		left = append(left, leftOut{b.mrn(folderType, f), folderType})
	}
	letGo(ctx, b.result, left)
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Freshdesk discovery completed")
	return b.result, nil
}

// needAgentNames reports whether any agent's display name is wanted: article authors, or group agents and escalation contacts.
func needAgentNames(config *Config, kb knowledgeBase, groups []group) bool {
	if config.IncludeOwners {
		for _, a := range kb.articles {
			if a.AgentID != 0 {
				return true
			}
		}
	}
	return config.IncludeGroupAgents && len(groups) > 0
}

// readKnowledgeBase reads the categories the config wants, their folders, nested folders and the articles in each.
func readKnowledgeBase(ctx context.Context, c *client, acct account, config *Config) (knowledgeBase, error) {
	var kb knowledgeBase
	cats, err := listAll[category](ctx, c, acct.base, "/api/v2/solutions/categories", "", nil, true)
	if err != nil {
		return kb, fmt.Errorf("listing Freshdesk solution categories: %w", err)
	}
	for _, cat := range cats {
		if cat.ID == 0 || (len(config.Categories) > 0 && !slices.Contains(config.Categories, id(cat.ID))) {
			continue
		}
		kb.categories = append(kb.categories, cat)
		top, err := listAll[folder](ctx, c, acct.base, "/api/v2/solutions/categories/"+id(cat.ID)+"/folders", "", nil, true)
		if err != nil {
			return kb, fmt.Errorf("listing the folders of solution category %d: %w", cat.ID, err)
		}
		if err := readFolders(ctx, c, acct, &kb, cat.ID, 0, top, 0); err != nil {
			return kb, err
		}
	}
	return kb, nil
}

func readFolders(ctx context.Context, c *client, acct account, kb *knowledgeBase, categoryID, parentID int64, folders []folder, depth int) error {
	for _, f := range folders {
		if f.ID == 0 {
			continue
		}
		if !f.open() {
			kb.leftOut = append(kb.leftOut, f.ID)
			continue
		}
		kb.folders = append(kb.folders, placedFolder{folder: f, categoryID: categoryID, parentID: parentID})
		arts, err := listAll[article](ctx, c, acct.base, "/api/v2/solutions/folders/"+id(f.ID)+"/articles", "", nil, true)
		if err != nil {
			return fmt.Errorf("listing the articles of solution folder %d: %w", f.ID, err)
		}
		for _, a := range arts {
			if a.FolderID == 0 {
				a.FolderID = f.ID
			}
			kb.articles = append(kb.articles, a)
		}
		if f.SubFoldersCount > 0 {
			if depth+1 >= maxFolderDepth {
				return fmt.Errorf("solution folder %d is nested more than %d deep", f.ID, maxFolderDepth)
			}
			subs, err := listAll[folder](ctx, c, acct.base, "/api/v2/solutions/folders/"+id(f.ID)+"/subfolders", "", nil, true)
			if err != nil {
				return fmt.Errorf("listing the folders in solution folder %d: %w", f.ID, err)
			}
			if err := readFolders(ctx, c, acct, kb, categoryID, f.ID, subs, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	acct   account
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
}

func newBuilder(config *Config, acct account) *builder {
	return &builder{config: config, acct: acct, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{}}
}

// mrn names an asset by its Freshdesk ID under the account's domain, so a rename keeps the asset and two accounts never share one.
func (b *builder) mrn(assetType string, n int64) string {
	return b.config.AssetMRN(assetType, provider, b.acct.domain, id(n))
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

// portal is an address in the account's support portal.
func (b *builder) portal(path string) string {
	return endpoint(b.acct.base, path, nil).String()
}

func (b *builder) addKnowledgeBase(kb knowledgeBase, names map[int64]string) {
	catName := map[int64]string{}
	for _, cat := range kb.categories {
		name := firstNonEmpty(oneLine(cat.Name), id(cat.ID))
		catName[cat.ID] = name
		link := b.portal("/support/solutions/" + id(cat.ID))
		b.add(categoryType, name, b.mrn(categoryType, cat.ID), cat.Description, link, map[string]any{"category_id": id(cat.ID), "url": link}, nil)
	}
	folders := map[int64]placedFolder{}
	for _, f := range kb.folders {
		folders[f.ID] = f
		m := b.mrn(folderType, f.ID)
		link := b.portal("/support/solutions/folders/" + id(f.ID))
		md := map[string]any{"folder_id": id(f.ID), "category_id": id(f.categoryID), "url": link}
		putIf(md, "category", catName[f.categoryID])
		putIf(md, "visibility", visibilityNames[f.Visibility])
		parent := b.mrn(categoryType, f.categoryID)
		if f.parentID != 0 {
			md["parent_folder_id"] = id(f.parentID)
			parent = b.mrn(folderType, f.parentID)
		}
		if b.add(folderType, firstNonEmpty(oneLine(f.Name), id(f.ID)), m, f.Description, link, md, nil) {
			b.edge(parent, m, "CONTAINS")
		}
	}
	for _, a := range kb.articles {
		if a.ID == 0 || (a.Status != articlePublished && !(b.config.IncludeDrafts && a.Status == articleDraft)) {
			continue
		}
		f, ok := folders[a.FolderID]
		if !ok {
			continue
		}
		m := b.mrn(articleType, a.ID)
		link := b.portal("/support/solutions/articles/" + id(a.ID))
		md := map[string]any{"article_id": id(a.ID), "folder_id": id(a.FolderID), "category_id": id(f.categoryID), "status": "published", "url": link}
		if a.Status == articleDraft {
			md["status"] = "draft"
		}
		putIf(md, "folder", firstNonEmpty(oneLine(f.Name), id(f.ID)))
		putIf(md, "category", catName[f.categoryID])
		putIf(md, "visibility", visibilityNames[f.Visibility])
		switch a.Type {
		case 1:
			md["article_type"] = "permanent"
		case 2:
			md["article_type"] = "workaround"
		}
		putIf(md, "created_at", a.CreatedAt)
		putIf(md, "updated_at", a.UpdatedAt)
		var tags []string
		for _, t := range a.Tags {
			if t = oneLine(t); t != "" && !slices.Contains(tags, t) {
				tags = append(tags, t)
			}
		}
		if len(tags) > 0 {
			md["tags"] = tags
		}
		if n := names[a.AgentID]; n != "" && b.config.IncludeOwners {
			md["owner"] = n
			md["owners"] = []string{n}
		}
		text := htmlToText(a.Description)
		if !b.add(articleType, firstNonEmpty(oneLine(a.Title), id(a.ID)), m, excerpt(text), link, md, tags) {
			continue
		}
		b.edge(b.mrn(folderType, a.FolderID), m, "CONTAINS")
		if b.config.IncludeContent && text != "" {
			b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: m, Content: capText(text, maxDocBytes), Source: provider})
			b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: m, MetricName: openStatistic, Value: 1})
		}
	}
}

func (b *builder) addGroup(g group, names map[int64]string) {
	if g.ID == 0 {
		return
	}
	md := map[string]any{"group_id": id(g.ID)}
	if g.UnassignedFor != nil {
		putIf(md, "escalate_after", oneLine(*g.UnassignedFor))
	}
	if g.AutoTicketAssn != nil {
		putIf(md, "assignment", assignmentNames[*g.AutoTicketAssn])
	}
	if b.config.IncludeGroupAgents {
		var escalate []string
		for _, aid := range rawIDs(g.EscalateTo) {
			if n := names[aid]; n != "" && !slices.Contains(escalate, n) {
				escalate = append(escalate, n)
			}
		}
		if len(escalate) > 0 {
			md["escalate_to"] = strings.Join(escalate, ", ")
		}
		var agents []string
		for _, aid := range g.AgentIDs {
			if n := names[aid]; n != "" && !slices.Contains(agents, n) {
				agents = append(agents, n)
			}
		}
		sort.Strings(agents)
		if len(agents) > maxGroupAgents {
			agents = agents[:maxGroupAgents]
			md["agents_truncated"] = true
		}
		if len(agents) > 0 {
			md["agents"] = agents
		}
	}
	b.add(teamType, firstNonEmpty(oneLine(g.Name), id(g.ID)), b.mrn(teamType, g.ID), g.Description, "", md, nil)
}

// rawIDs reads an ID Freshdesk sends as a number, or as a list of numbers in its newer group shape.
func rawIDs(raw json.RawMessage) []int64 {
	var n int64
	if json.Unmarshal(raw, &n) == nil && n != 0 {
		return []int64{n}
	}
	var list []int64
	_ = json.Unmarshal(raw, &list)
	return list
}

// readSupport catalogues the support configuration the config asks for.
func (b *builder) readSupport(ctx context.Context, c *client) error {
	base := b.acct.base
	if b.config.IncludeTicketFields {
		// The ticket field list is not paged.
		fields, err := listAll[ticketField](ctx, c, base, "/api/v2/ticket_fields", "", nil, false)
		if err != nil {
			return fmt.Errorf("listing Freshdesk ticket fields: %w", err)
		}
		sort.SliceStable(fields, func(i, j int) bool { return fields[i].Position < fields[j].Position })
		cols := make([]fieldColumn, 0, len(fields))
		for _, f := range fields {
			if f.ID != 0 {
				cols = append(cols, column(f))
			}
		}
		m := b.config.AssetMRN(ticketSchemaType, provider, b.acct.domain, "tickets")
		if b.add(ticketSchemaType, "Tickets", m, "The fields of a ticket in this Freshdesk account", "", map[string]any{"domain": b.acct.domain}, nil) {
			if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
				return fmt.Errorf("attaching ticket fields: %w", err)
			}
		}
	}

	if b.config.IncludeProducts {
		products, err := listAll[product](ctx, c, base, "/api/v2/products", "", nil, true)
		if err != nil {
			return fmt.Errorf("listing Freshdesk products: %w", err)
		}
		for _, p := range products {
			if p.ID != 0 {
				b.add(productType, firstNonEmpty(oneLine(p.Name), id(p.ID)), b.mrn(productType, p.ID), p.Description, "", map[string]any{"product_id": id(p.ID)}, nil)
			}
		}
		if b.config.IncludeGroups && len(products) > 0 {
			// A product's mailboxes route its tickets to groups, the only place Freshdesk ties a product to a group. Only the two IDs are decoded: never addresses or mail server settings.
			boxes, err := listAll[mailbox](ctx, c, base, "/api/v2/email/mailboxes", "", nil, true)
			if err != nil {
				return fmt.Errorf("listing Freshdesk mailboxes to link products to groups: %w", err)
			}
			for _, mb := range boxes {
				if mb.ProductID != nil && mb.GroupID != nil {
					b.edge(b.mrn(productType, *mb.ProductID), b.mrn(teamType, *mb.GroupID), "CONTAINS")
				}
			}
		}
	}

	if b.config.IncludeSLAPolicies {
		policies, err := listAll[slaPolicy](ctx, c, base, "/api/v2/sla_policies", "", nil, true)
		if err != nil {
			return fmt.Errorf("listing Freshdesk SLA policies: %w", err)
		}
		for _, p := range policies {
			if p.ID == 0 || (!p.Active && !b.config.IncludeInactive) {
				continue
			}
			m := b.mrn(slaPolicyType, p.ID)
			md := map[string]any{"policy_id": id(p.ID), "active": p.Active, "default": p.IsDefault}
			var targets []string
			for _, pr := range slaPriorities {
				t, ok := p.SLATarget[pr.key]
				if !ok {
					continue
				}
				hours := "calendar hours"
				if t.BusinessHours {
					hours = "business hours"
				}
				targets = append(targets, fmt.Sprintf("%s respond %d min resolve %d min (%s)", pr.name, t.RespondWithin/60, t.ResolveWithin/60, hours))
			}
			if len(targets) > 0 {
				md["targets"] = targets
			}
			if b.add(slaPolicyType, firstNonEmpty(oneLine(p.Name), id(p.ID)), m, p.Description, "", md, nil) {
				for _, gid := range p.ApplicableTo.GroupIDs {
					b.edge(m, b.mrn(teamType, gid), "FEEDS")
				}
			}
		}
	}

	if b.config.IncludeAutomations {
		for _, k := range automationKinds {
			rules, err := listAll[rule](ctx, c, base, "/api/v2/automations/"+strconv.Itoa(k.id)+"/rules", "rules", nil, true)
			if err != nil {
				return fmt.Errorf("listing Freshdesk %s automation rules: %w", strings.ReplaceAll(k.kind, "_", " "), err)
			}
			for _, r := range rules {
				if r.ID == 0 || (!r.Active && !b.config.IncludeInactive) {
					continue
				}
				md := map[string]any{"rule_id": id(r.ID), "kind": k.kind, "active": r.Active}
				var events []string
				for _, e := range r.Events {
					if f := oneLine(e.FieldName); f != "" && !slices.Contains(events, f) {
						events = append(events, f)
					}
				}
				if len(events) > 0 {
					md["events"] = events
				}
				b.add(automationType, firstNonEmpty(oneLine(r.Name), id(r.ID)), b.mrn(automationType, r.ID), "", "", md, nil)
			}
		}
	}
	return nil
}

// fieldColumn is a ticket field as a column: the canonical column plus Freshdesk's choices and required flags.
type fieldColumn struct {
	pluginsdk.Column
	FieldName            string   `json:"field_name"`
	Choices              []string `json:"choices,omitempty"`
	ChoicesTruncated     bool     `json:"choices_truncated,omitempty"`
	RequiredForCustomers bool     `json:"required_for_customers,omitempty"`
	RequiredForClosure   bool     `json:"required_for_closure,omitempty"`
}

// noChoices lists the field types whose choices are people or customers: the agent, requester and company pickers. Their choices are never read.
var noChoices = map[string]bool{"default_agent": true, "default_requester": true, "default_company": true, "default_internal_agent": true}

// column is a ticket field as a schema column: named by its agent label, typed by its Freshdesk field type, required when agents must fill it in.
func column(f ticketField) fieldColumn {
	col := fieldColumn{
		Column: pluginsdk.Column{
			Name:        firstNonEmpty(oneLine(f.Label), oneLine(f.Name), id(f.ID)),
			DataType:    firstNonEmpty(oneLine(f.Type), "text"),
			Nullable:    !f.RequiredForAgents,
			Description: oneLine(f.Description),
		},
		FieldName:            oneLine(f.Name),
		RequiredForCustomers: f.RequiredForCustomers,
		RequiredForClosure:   f.RequiredForClosure,
	}
	if noChoices[f.Type] {
		return col
	}
	all := choices(f.Type, f.Choices)
	if len(all) > maxChoices {
		all = all[:maxChoices]
		col.ChoicesTruncated = true
	}
	col.Choices = all
	return col
}

// choices reads a ticket field's choices, which Freshdesk sends in one of several shapes: a list of strings (dropdowns, ticket type), a list of single-key objects whose keys are the first level (nested fields), a map of label to number (priority, source, group, product) ordered by number, or for status a map of number to [agent label, customer label] ordered by number.
func choices(fieldType string, raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var out []string
	add := func(s string) {
		if s = oneLine(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		for _, item := range list {
			var s string
			if json.Unmarshal(item, &s) == nil {
				add(s)
				continue
			}
			var obj map[string]json.RawMessage
			if json.Unmarshal(item, &obj) == nil {
				var v struct {
					Value string `json:"value"`
				}
				if _, ok := obj["value"]; ok && json.Unmarshal(item, &v) == nil {
					add(v.Value)
					continue
				}
				keys := make([]string, 0, len(obj))
				for k := range obj {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					add(k)
				}
			}
		}
		return out
	}
	if fieldType == "default_status" {
		var m map[string][]string
		if json.Unmarshal(raw, &m) == nil {
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool { return numberOf(keys[i]) < numberOf(keys[j]) })
			for _, k := range keys {
				if len(m[k]) > 0 {
					add(m[k][0])
				}
			}
			return out
		}
	}
	var m map[string]json.Number
	if json.Unmarshal(raw, &m) == nil {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			a, b := numberOf(string(m[keys[i]])), numberOf(string(m[keys[j]]))
			if a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys {
			add(k)
		}
	}
	return out
}

func numberOf(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Freshdesk", Icon: "freshdesk", URL: link}}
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
