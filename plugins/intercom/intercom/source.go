// Package intercom catalogues an Intercom workspace: its help centers with their collections, sections and articles, and the configuration of its support inbox: teams, tags, the conversation data attributes as a schema and ticket types with their attributes. Conversations, contacts and companies are never catalogued. Its tools search articles, read a conversation when a runner allows it, add internal notes, assign conversations to teams and write draft articles, and its trigger reports new priority or tagged conversations in watched teams.
package intercom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Intercom"

	helpCenterType         = "Help Center"
	collectionType         = "Collection"
	sectionType            = "Section"
	articleType            = "Article"
	teamType               = "Team"
	tagType                = "Tag"
	conversationSchemaType = "Conversation Schema"
	ticketTypeType         = "Ticket Type"

	regionUS = "us"
	regionEU = "eu"
	regionAU = "au"

	// maxNesting bounds how deep a chain of nested collections is followed, so a loop in what Intercom returns cannot hang a run.
	maxNesting = 16
)

// idPattern is the shape of an Intercom object ID: digits.
var idPattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// Config for the Intercom plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it to an OAuth access token from the Intercom connection before every run.
	Token string `json:"token,omitempty" label:"Access token" description:"An Intercom access token, from the Authentication page of an app in the Intercom Developer Hub. It reads the whole workspace, and everyone who can view assets in Marmot can see what is read with it, except articles for a chosen audience." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Intercom" stores. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Intercom connection" description:"Set by Marmot when the pipeline is connected to Intercom." hidden:"true" sensitive:"true"`
	Region     string `json:"region,omitempty" label:"Region" description:"The Intercom region your workspace is hosted in: us, eu or au." validate:"omitempty,oneof=us eu au" default:"us"`

	IncludeHelpCenters            bool     `json:"include_help_centers" group:"Discovery" label:"Help centers" description:"Catalog help centers with their collections, sections and articles." default:"true"`
	HelpCenters                   []string `json:"help_centers,omitempty" group:"Discovery" label:"Help center IDs" description:"IDs of the help centers to catalog. Empty catalogs every help center."`
	IncludeDrafts                 bool     `json:"include_drafts" group:"Discovery" label:"Draft articles" description:"Also catalog draft articles, with their state in metadata. Only published articles are cataloged otherwise." default:"false"`
	IncludeContent                bool     `json:"include_content" group:"Discovery" label:"Article text" description:"Attach each article's text as documentation, up to 128 KiB." default:"true"`
	IncludeOwners                 bool     `json:"include_owners" group:"Discovery" label:"Teammate names" description:"Make each article's author its owner and list each team's members, by display name only." default:"true"`
	IncludeTeams                  bool     `json:"include_teams" group:"Discovery" label:"Teams" description:"Catalog inbox teams." default:"true"`
	IncludeTags                   bool     `json:"include_tags" group:"Discovery" label:"Tags" description:"Catalog the workspace's tags by name." default:"true"`
	IncludeConversationAttributes bool     `json:"include_conversation_attributes" group:"Discovery" label:"Conversation data attributes" description:"Catalog the conversation data attributes as the columns of one schema asset." default:"true"`
	IncludeTicketTypes            bool     `json:"include_ticket_types" group:"Discovery" label:"Ticket types" description:"Catalog ticket types, with their attributes as columns." default:"true"`
	IncludeArchived               bool     `json:"include_archived" group:"Discovery" label:"Archived items" description:"Also catalog archived ticket types, ticket type attributes and conversation data attributes." default:"false"`

	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Articles only some may see" description:"Also catalog the articles that only a chosen audience may see, and open the texts of those Intercom names no audience for. Everyone who can view assets in Marmot then sees them, and the tools read them." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${INTERCOM_ACCESS_TOKEN}"
region: "us"
tags:
  - "intercom"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "intercom",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Intercom",
		Description:   "Discover Intercom help center articles, collections, teams, tags, conversation data attributes and ticket types, without reading conversations",
		Icon:          "intercom",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// A help center's collections and articles are paged lists, and each kind of configuration is one more call.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(HelpCenterFields{}, helpCenterType, "Intercom help center metadata fields"),
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "Intercom help center collection metadata fields"),
			pluginsdk.AssetSchemaOf(SectionFields{}, sectionType, "Intercom nested collection metadata fields"),
			pluginsdk.AssetSchemaOf(ArticleFields{}, articleType, "Intercom help center article metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Intercom team metadata fields. Teammates appear by display name only"),
			pluginsdk.AssetSchemaOf(TagFields{}, tagType, "Intercom tag metadata fields"),
			pluginsdk.AssetSchemaOf(ConversationSchemaFields{}, conversationSchemaType, "Intercom conversation schema metadata fields. Conversations themselves are never read"),
			pluginsdk.AssetSchemaOf(TicketTypeFields{}, ticketTypeType, "Intercom ticket type metadata fields"),
		},
	}
}

// Source implements the Intercom plugin.
type Source struct {
	// baseURL replaces the region's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// sleep, when set, replaces waiting between retries. Tests set it.
	sleep func(context.Context, time.Duration) error
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Intercom. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.Region == "" {
		config.Region = regionUS
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_help_centers":            &config.IncludeHelpCenters,
		"include_content":                 &config.IncludeContent,
		"include_owners":                  &config.IncludeOwners,
		"include_teams":                   &config.IncludeTeams,
		"include_tags":                    &config.IncludeTags,
		"include_conversation_attributes": &config.IncludeConversationAttributes,
		"include_ticket_types":            &config.IncludeTicketTypes,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	for _, id := range config.HelpCenters {
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("help_centers: %q is not an Intercom help center ID", id)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Intercom, which this Marmot cannot use; set an access token instead")

// credential returns the token to call Intercom with. A token alongside a connection is the access token Marmot set from it; a connection left in the config with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Intercom access token: set one, or connect the pipeline to Intercom")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, s.apiBase(config), token, userAgent)
	c.now = s.clock
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

func (s *Source) apiBase(config *Config) string {
	if s.baseURL != "" {
		return s.baseURL
	}
	switch config.Region {
	case regionEU:
		return euBaseURL
	case regionAU:
		return auBaseURL
	}
	return usBaseURL
}

// Validate validates the plugin configuration without calling Intercom.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// flexID is an Intercom ID, which the API sends as a string in some places and a number in others.
type flexID string

func (f *flexID) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if bytes.Equal(raw, []byte("null")) {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		*f = flexID(oneLine(s))
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("an Intercom ID is neither a string nor a number: %s", capText(string(raw), 40))
	}
	*f = flexID(n.String())
	return nil
}

// Intercom records, holding only the fields the plugin uses. Teammates' email addresses are never decoded.
type (
	me struct {
		ID  flexID `json:"id"`
		App *struct {
			IDCode string `json:"id_code"`
			Name   string `json:"name"`
		} `json:"app"`
	}
	helpCenter struct {
		ID              flexID  `json:"id"`
		Identifier      string  `json:"identifier"`
		DisplayName     string  `json:"display_name"`
		URL             string  `json:"url"`
		CustomDomain    *string `json:"custom_domain"`
		WebsiteTurnedOn bool    `json:"website_turned_on"`
	}
	collection struct {
		ID            flexID  `json:"id"`
		Name          string  `json:"name"`
		Description   *string `json:"description"`
		URL           *string `json:"url"`
		DefaultLocale string  `json:"default_locale"`
		ParentID      flexID  `json:"parent_id"`
		HelpCenterID  flexID  `json:"help_center_id"`
	}
	tagList struct {
		Tags []tag `json:"tags"`
	}
	tag struct {
		ID   flexID `json:"id"`
		Name string `json:"name"`
	}
	article struct {
		ID          flexID  `json:"id"`
		Title       string  `json:"title"`
		Description *string `json:"description"`
		Body        *string `json:"body"`
		AuthorID    flexID  `json:"author_id"`
		State       string  `json:"state"`
		CreatedAt   int64   `json:"created_at"`
		UpdatedAt   int64   `json:"updated_at"`
		URL         *string `json:"url"`
		// ParentID and ParentType are sent by apiVersion; audienceVersion sends ParentIDs and HelpCenterAudience in their place.
		ParentID           flexID   `json:"parent_id"`
		ParentType         *string  `json:"parent_type"`
		ParentIDs          []flexID `json:"parent_ids"`
		HelpCenterAudience *string  `json:"help_center_audience"`
		DefaultLocale      string   `json:"default_locale"`
		Tags               tagList  `json:"tags"`
	}
	team struct {
		ID                 flexID   `json:"id"`
		Name               string   `json:"name"`
		AdminIDs           []flexID `json:"admin_ids"`
		AssignmentLimit    *int     `json:"assignment_limit"`
		DistributionMethod *string  `json:"distribution_method"`
	}
	admin struct {
		ID   flexID `json:"id"`
		Name string `json:"name"`
	}
	dataAttribute struct {
		Name        string `json:"name"`
		FullName    string `json:"full_name"`
		Label       string `json:"label"`
		Description string `json:"description"`
		DataType    string `json:"data_type"`
		Archived    bool   `json:"archived"`
	}
	ticketTypeAttribute struct {
		ID               flexID `json:"id"`
		Name             string `json:"name"`
		Description      string `json:"description"`
		DataType         string `json:"data_type"`
		RequiredToCreate bool   `json:"required_to_create"`
		Archived         bool   `json:"archived"`
		Order            int    `json:"order"`
	}
	ticketType struct {
		ID                   flexID `json:"id"`
		Category             string `json:"category"`
		Name                 string `json:"name"`
		Description          string `json:"description"`
		Archived             bool   `json:"archived"`
		TicketTypeAttributes struct {
			TicketTypeAttributes []ticketTypeAttribute `json:"ticket_type_attributes"`
		} `json:"ticket_type_attributes"`
	}
)

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// whoAmI reads the teammate the token belongs to and the workspace it signs in to.
func whoAmI(ctx context.Context, c *client) (*me, error) {
	var out me
	if err := c.get(ctx, "/me", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the Intercom workspace: %w", err)
	}
	if out.App == nil || !idCodePattern.MatchString(out.App.IDCode) {
		return nil, errors.New("reading the Intercom workspace: Intercom named no workspace for this token")
	}
	return &out, nil
}

// idCodePattern is the shape of an Intercom workspace ID, such as ecahpwf5.
var idCodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Discover catalogues the workspace. Any read that fails fails the run, so a denied or broken call never sends assets with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-intercom")
	if err != nil {
		return nil, err
	}
	who, err := whoAmI(ctx, c)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, who.App.IDCode)

	names := map[flexID]string{}
	if config.IncludeOwners && (config.IncludeHelpCenters || config.IncludeTeams) {
		var out struct {
			Admins []admin `json:"admins"`
		}
		if err := c.get(ctx, "/admins", nil, &out); err != nil {
			return nil, fmt.Errorf("listing Intercom teammates: %w", err)
		}
		for _, a := range out.Admins {
			if n := oneLine(a.Name); a.ID != "" && n != "" {
				names[a.ID] = n
			}
		}
	}

	if config.IncludeHelpCenters {
		if err := b.readHelpCenters(ctx, c, names); err != nil {
			return nil, err
		}
	}
	if config.IncludeTeams {
		var out struct {
			Teams []team `json:"teams"`
		}
		if err := c.get(ctx, "/teams", nil, &out); err != nil {
			return nil, fmt.Errorf("listing Intercom teams: %w", err)
		}
		for _, t := range out.Teams {
			b.addTeam(t, names)
		}
	}
	if config.IncludeTags {
		var out struct {
			Data []tag `json:"data"`
		}
		if err := c.get(ctx, "/tags", nil, &out); err != nil {
			return nil, fmt.Errorf("listing Intercom tags: %w", err)
		}
		for _, t := range out.Data {
			if t.ID != "" {
				b.add(tagType, firstNonEmpty(oneLine(t.Name), string(t.ID)), b.mrn(tagType, t.ID), "", "", map[string]any{"tag_id": string(t.ID)}, nil)
			}
		}
	}
	if config.IncludeConversationAttributes {
		if err := b.readConversationSchema(ctx, c); err != nil {
			return nil, err
		}
	}
	if config.IncludeTicketTypes {
		if err := b.readTicketTypes(ctx, c); err != nil {
			return nil, err
		}
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Intercom discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config    *Config
	workspace string
	result    *pluginsdk.DiscoveryResult
	seen      map[string]bool
	edges     map[string]bool
}

func newBuilder(config *Config, workspace string) *builder {
	return &builder{
		config:    config,
		workspace: workspace,
		result:    &pluginsdk.DiscoveryResult{},
		seen:      map[string]bool{},
		edges:     map[string]bool{},
	}
}

// mrn names an asset by its Intercom ID under the workspace's ID, so a rename keeps the asset and two workspaces never share one.
func (b *builder) mrn(assetType string, id flexID) string {
	return b.config.AssetMRN(assetType, provider, b.workspace, string(id))
}

// placedCollection is a collection with where it sits: the help center it belongs to and whether it is nested in another collection, which makes it a section.
type placedCollection struct {
	collection
	helpCenter flexID
	nested     bool
}

// readHelpCenters catalogues the help centers the config asks for, their collections and sections, and their articles.
func (b *builder) readHelpCenters(ctx context.Context, c *client, names map[flexID]string) error {
	var hcOut struct {
		Data []helpCenter `json:"data"`
	}
	if err := c.get(ctx, "/help_center/help_centers", nil, &hcOut); err != nil {
		return fmt.Errorf("listing Intercom help centers: %w", err)
	}
	collections, err := listAll[collection](ctx, c, "/help_center/collections", nil)
	if err != nil {
		return fmt.Errorf("listing Intercom help center collections: %w", err)
	}
	articles, err := listAll[article](ctx, c.at(audienceVersion), "/articles", nil)
	if err != nil {
		return fmt.Errorf("listing Intercom articles: %w", err)
	}

	centers := map[flexID]helpCenter{}
	for _, hc := range hcOut.Data {
		if hc.ID == "" || (len(b.config.HelpCenters) > 0 && !slices.Contains(b.config.HelpCenters, string(hc.ID))) {
			continue
		}
		centers[hc.ID] = hc
	}
	// A workspace with one help center may send collections without a help_center_id; they are in that one.
	var only flexID
	if len(hcOut.Data) == 1 {
		only = hcOut.Data[0].ID
	}

	byID := map[flexID]collection{}
	for _, col := range collections {
		if col.ID != "" {
			byID[col.ID] = col
		}
	}
	placed := map[flexID]placedCollection{}
	for _, col := range collections {
		if col.ID == "" {
			continue
		}
		root, ok := rootOf(col, byID)
		if !ok {
			continue
		}
		hcID := root.HelpCenterID
		if hcID == "" {
			hcID = only
		}
		if _, ok := centers[hcID]; !ok {
			continue
		}
		placed[col.ID] = placedCollection{collection: col, helpCenter: hcID, nested: col.ParentID != ""}
	}

	for _, hc := range hcOut.Data {
		if _, ok := centers[hc.ID]; !ok {
			continue
		}
		md := map[string]any{"help_center_id": string(hc.ID), "website_turned_on": hc.WebsiteTurnedOn}
		putIf(md, "identifier", oneLine(hc.Identifier))
		putIf(md, "url", hc.URL)
		putIf(md, "custom_domain", oneLine(str(hc.CustomDomain)))
		b.add(helpCenterType, centerName(hc), b.mrn(helpCenterType, hc.ID), "", hc.URL, md, nil)
	}

	for _, col := range collections {
		p, ok := placed[col.ID]
		if !ok {
			continue
		}
		hcName := centerName(centers[p.helpCenter])
		name := firstNonEmpty(oneLine(col.Name), string(col.ID))
		if !p.nested {
			md := map[string]any{"collection_id": string(col.ID), "help_center_id": string(p.helpCenter), "help_center": hcName}
			putIf(md, "default_locale", col.DefaultLocale)
			putIf(md, "url", str(col.URL))
			b.add(collectionType, name, b.mrn(collectionType, col.ID), str(col.Description), str(col.URL), md, nil)
			continue
		}
		md := map[string]any{"section_id": string(col.ID), "parent_collection_id": string(col.ParentID), "help_center_id": string(p.helpCenter), "help_center": hcName}
		putIf(md, "parent_collection", oneLine(placed[col.ParentID].Name))
		putIf(md, "default_locale", col.DefaultLocale)
		putIf(md, "url", str(col.URL))
		b.add(sectionType, name, b.mrn(sectionType, col.ID), str(col.Description), str(col.URL), md, nil)
	}
	// Edges once every collection is in, so a section read before its parent still hangs under it.
	for _, col := range collections {
		p, ok := placed[col.ID]
		if !ok {
			continue
		}
		if p.nested {
			b.edge(b.collectionMRN(placed, col.ParentID), b.mrn(sectionType, col.ID), "CONTAINS")
		} else {
			b.edge(b.mrn(helpCenterType, p.helpCenter), b.mrn(collectionType, col.ID), "CONTAINS")
		}
	}

	known := map[string]bool{}
	var restricted []leftOut
	for _, a := range articles {
		if a.ID == "" || (a.State != "published" && !b.config.IncludeDrafts) {
			continue
		}
		if a.restricted() && !b.config.IncludeLimited {
			restricted = append(restricted, leftOut{b.mrn(articleType, a.ID), articleType})
			continue
		}
		var holders []flexID
		for _, id := range innermost(a.ParentIDs, byID) {
			if _, ok := placed[id]; ok {
				holders = append(holders, id)
			}
		}
		inCollection := len(holders) > 0
		// An article outside the help centers the config names is left out; one in no collection only when every help center is cataloged.
		if !inCollection && (len(a.ParentIDs) > 0 || len(b.config.HelpCenters) > 0) {
			continue
		}
		m := b.mrn(articleType, a.ID)
		md := map[string]any{"article_id": string(a.ID), "state": a.State}
		if inCollection {
			parent := placed[holders[0]]
			md["collection_id"] = string(parent.ID)
			putIf(md, "collection", oneLine(parent.Name))
			md["help_center_id"] = string(parent.helpCenter)
			md["help_center"] = centerName(centers[parent.helpCenter])
		}
		putIf(md, "default_locale", a.DefaultLocale)
		putIf(md, "created_at", unixTime(a.CreatedAt))
		putIf(md, "updated_at", unixTime(a.UpdatedAt))
		putIf(md, "url", str(a.URL))
		var labels []string
		for _, t := range a.Tags.Tags {
			if l := oneLine(t.Name); l != "" && !slices.Contains(labels, l) {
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
		text := htmlToText(str(a.Body))
		// A draft is for the teammates who write it, whatever its audience will be.
		known[m] = str(a.HelpCenterAudience) != "" && a.State == "published"
		description := oneLine(str(a.Description))
		if description == "" && (known[m] || b.config.IncludeLimited) {
			description = excerpt(text)
		}
		if !b.add(articleType, firstNonEmpty(oneLine(a.Title), string(a.ID)), m, description, str(a.URL), md, labels) {
			continue
		}
		for _, id := range holders {
			b.edge(b.collectionMRN(placed, id), m, "CONTAINS")
		}
		if b.config.IncludeContent && text != "" {
			b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: m, Content: capText(text, maxDocBytes), Source: provider})
		}
	}
	sayWhoMaySee(b.result, b.config.IncludeLimited, func(mrn string) string {
		if known[mrn] {
			return ""
		}
		return closedReason
	})
	letGo(ctx, b.result, restricted)
	if len(restricted) > 0 {
		log.Warn().Int("articles", len(restricted)).Msg("Left out the articles only a chosen audience may see")
	}
	return nil
}

// openAudiences are the audiences of an article that are not one somebody chose the members of.
var openAudiences = []string{"", "everyone", "all_users", "all_visitors", "all_leads", "all_visitors_and_leads"}

// restricted reports whether only a chosen audience may see an article. An audience the plugin does not know counts as one; none set does not.
func (a *article) restricted() bool {
	return a.HelpCenterAudience != nil && !slices.Contains(openAudiences, *a.HelpCenterAudience)
}

// innermost drops from an article's parents those that hold another of them, since Intercom may list a section together with the collections around it.
func innermost(parents []flexID, byID map[flexID]collection) []flexID {
	around := map[flexID]bool{}
	for _, id := range parents {
		seen := map[flexID]bool{id: true}
		for up := byID[id].ParentID; up != "" && !seen[up]; up = byID[up].ParentID {
			seen[up], around[up] = true, true
		}
	}
	var out []flexID
	for _, id := range parents {
		if !around[id] && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// rootOf follows a collection's parents to the top-level collection it sits under. It fails for a parent Intercom did not return or a chain that loops.
func rootOf(col collection, byID map[flexID]collection) (collection, bool) {
	for range maxNesting {
		if col.ParentID == "" {
			return col, true
		}
		parent, ok := byID[col.ParentID]
		if !ok {
			return collection{}, false
		}
		col = parent
	}
	return collection{}, false
}

func (b *builder) collectionMRN(placed map[flexID]placedCollection, id flexID) string {
	if placed[id].nested {
		return b.mrn(sectionType, id)
	}
	return b.mrn(collectionType, id)
}

func centerName(hc helpCenter) string {
	return firstNonEmpty(oneLine(hc.DisplayName), oneLine(hc.Identifier), string(hc.ID))
}

func (b *builder) addTeam(t team, names map[flexID]string) {
	if t.ID == "" {
		return
	}
	md := map[string]any{"team_id": string(t.ID)}
	var members []string
	for _, id := range t.AdminIDs {
		if n := names[id]; n != "" && !slices.Contains(members, n) {
			members = append(members, n)
		}
	}
	slices.Sort(members)
	if len(members) > 0 {
		md["members"] = members
	}
	putIf(md, "distribution_method", oneLine(str(t.DistributionMethod)))
	if t.AssignmentLimit != nil && *t.AssignmentLimit > 0 {
		md["assignment_limit"] = *t.AssignmentLimit
	}
	b.add(teamType, firstNonEmpty(oneLine(t.Name), string(t.ID)), b.mrn(teamType, t.ID), "", "", md, nil)
}

// readConversationSchema catalogues the conversation data attributes as the columns of one schema asset.
func (b *builder) readConversationSchema(ctx context.Context, c *client) error {
	q := url.Values{"model": {"conversation"}}
	if b.config.IncludeArchived {
		q.Set("include_archived", "true")
	}
	var out struct {
		Data []dataAttribute `json:"data"`
	}
	if err := c.get(ctx, "/data_attributes", q, &out); err != nil {
		return fmt.Errorf("listing Intercom conversation data attributes: %w", err)
	}
	var cols []pluginsdk.Column
	for _, a := range out.Data {
		if a.Archived && !b.config.IncludeArchived {
			continue
		}
		name := firstNonEmpty(oneLine(a.FullName), oneLine(a.Name))
		if name == "" {
			continue
		}
		cols = append(cols, pluginsdk.Column{
			Name:        name,
			DataType:    firstNonEmpty(oneLine(a.DataType), "string"),
			Nullable:    true,
			Description: firstNonEmpty(oneLine(a.Description), oneLine(a.Label)),
		})
	}
	m := b.config.AssetMRN(conversationSchemaType, provider, b.workspace, "conversations")
	if b.add(conversationSchemaType, "Conversations", m, "The data attributes of a conversation in this Intercom workspace", "", map[string]any{"workspace_id": b.workspace}, nil) {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching conversation data attributes: %w", err)
		}
	}
	return nil
}

// readTicketTypes catalogues each ticket type with its attributes as columns, in the order Intercom shows them.
func (b *builder) readTicketTypes(ctx context.Context, c *client) error {
	var out struct {
		Data []ticketType `json:"data"`
	}
	if err := c.get(ctx, "/ticket_types", nil, &out); err != nil {
		return fmt.Errorf("listing Intercom ticket types: %w", err)
	}
	for _, tt := range out.Data {
		if tt.ID == "" || (tt.Archived && !b.config.IncludeArchived) {
			continue
		}
		md := map[string]any{"ticket_type_id": string(tt.ID), "archived": tt.Archived}
		putIf(md, "category", oneLine(tt.Category))
		if !b.add(ticketTypeType, firstNonEmpty(oneLine(tt.Name), string(tt.ID)), b.mrn(ticketTypeType, tt.ID), tt.Description, "", md, nil) {
			continue
		}
		attrs := slices.Clone(tt.TicketTypeAttributes.TicketTypeAttributes)
		slices.SortStableFunc(attrs, func(x, y ticketTypeAttribute) int { return x.Order - y.Order })
		var cols []pluginsdk.Column
		for _, a := range attrs {
			if (a.Archived && !b.config.IncludeArchived) || oneLine(a.Name) == "" {
				continue
			}
			cols = append(cols, pluginsdk.Column{
				Name:        oneLine(a.Name),
				DataType:    firstNonEmpty(oneLine(a.DataType), "string"),
				Nullable:    !a.RequiredToCreate,
				Description: oneLine(a.Description),
			})
		}
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the attributes of ticket type %s: %w", tt.ID, err)
		}
	}
	return nil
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
	if u, err := url.Parse(link); err == nil && u.Scheme == "https" && u.Host != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Intercom", Icon: "intercom", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// unixTime renders an Intercom timestamp, in seconds since 1970, as RFC 3339 in UTC; zero is no time.
func unixTime(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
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

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
