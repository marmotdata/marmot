// Package okta catalogues the groups and applications of an Okta Workforce Identity org, the org structure behind ownership: groups with their rules and, when asked for, their members by work email and display name, and applications with the groups assigned to them as lineage. Users are never catalogued as assets. Its tools list and change the members of groups a runner allows, and its trigger reports people added to watched groups.
package okta

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	oktasdk "github.com/okta/okta-sdk-golang/v6/okta"
	"github.com/rs/zerolog/log"
)

const (
	provider  = "Okta"
	groupType = "Group"
	appType   = "Application"

	methodAPIToken   = "api_token"
	methodPrivateKey = "private_key"

	groupOkta    = "OKTA_GROUP"
	groupApp     = "APP_GROUP"
	groupBuiltIn = "BUILT_IN"

	defaultMaxMembers = 200
	maxMaxMembers     = 2000
)

var (
	// groupIDPattern and userIDPattern are the shapes of Okta object IDs, such as 00g1emaKYZTWRYYRRTSK.
	groupIDPattern = regexp.MustCompile(`^00g[A-Za-z0-9]{10,30}$`)
	appIDPattern   = regexp.MustCompile(`^0oa[A-Za-z0-9]{10,30}$`)
)

// Config for the Okta plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	OrgURL string `json:"org_url" label:"Okta org URL" description:"Your Okta org, such as https://acme.okta.com, without -admin." validate:"required"`

	APIToken     string `json:"api_token,omitempty" group:"Authentication" label:"API token" description:"An Okta API token. It acts with the permissions of the admin who created it; a read-only admin is enough to catalog the org." sensitive:"true"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"Client ID of an Okta API service app that signs in with a private key."`
	PrivateKey   string `json:"private_key,omitempty" group:"Authentication" label:"Private key" description:"The service app's private key in PEM form, RSA or EC." sensitive:"true"`
	PrivateKeyID string `json:"private_key_id,omitempty" group:"Authentication" label:"Key ID" description:"The kid of the private key, when the app has more than one key."`

	GroupTypes          []string `json:"group_types,omitempty" group:"Discovery" label:"Group types" description:"Kinds of group to catalog: OKTA_GROUP, APP_GROUP (imported from a directory or app) and BUILT_IN (such as Everyone)." default:"[\"OKTA_GROUP\",\"APP_GROUP\"]"`
	IncludeApps         bool     `json:"include_apps" group:"Discovery" label:"Applications" description:"Catalog applications, with the groups assigned to each as lineage." default:"true"`
	IncludeInactiveApps bool     `json:"include_inactive_apps" group:"Discovery" label:"Inactive applications" description:"Also catalog deactivated applications." default:"false"`
	IncludeGroupRules   bool     `json:"include_group_rules" group:"Discovery" label:"Group rules" description:"Record the active rules that assign people to each group, with lineage from the groups a rule names." default:"true"`
	IncludeMembers      bool     `json:"include_members" group:"Discovery" label:"Members" description:"Record each group's members by work email and display name. Off by default." default:"false"`
	MaxMembers          int      `json:"max_members,omitempty" group:"Discovery" label:"Most members per group" description:"Most members recorded for one group; a larger group is marked as cut short." default:"200" validate:"omitempty,min=1,max=2000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Groups tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
org_url: "https://acme.okta.com"
api_token: "${OKTA_API_TOKEN}"
include_members: false
tags:
  - "okta"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "okta",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Okta",
		Description:   "Discover groups, group rules and applications from Okta, with the groups assigned to each application as lineage",
		Icon:          "okta",
		Category:      "identity",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn: []pluginsdk.SignInMethod{
			{
				ID: methodAPIToken, Label: "API token", Description: "Paste an API token.",
				Fields: []string{"api_token"}, Required: []string{"api_token"},
			},
			{
				ID: methodPrivateKey, Label: "Service app", Description: "Sign in as an API service app with a private key.",
				Fields: []string{"client_id", "private_key", "private_key_id"}, Required: []string{"client_id", "private_key"},
				Recommended: 1,
			},
		},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "Okta group metadata fields. Members are recorded only when include_members is on, by work email and display name"),
			pluginsdk.AssetSchemaOf(AppFields{}, appType, "Okta application metadata fields. Credentials, sign-on settings and user assignments are never read"),
		},
	}
}

// Source implements the Okta plugin.
type Source struct {
	// transport replaces the HTTP transport. Only tests set it, to reach a fake.
	transport http.RoundTripper
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// method says how the config signs in: a client ID chooses the service app.
func (c *Config) method() string {
	if c.ClientID != "" || c.PrivateKey != "" {
		return methodPrivateKey
	}
	return methodAPIToken
}

// loadConfig decodes, defaults and checks a raw config without calling Okta. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_apps":        &config.IncludeApps,
		"include_group_rules": &config.IncludeGroupRules,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if len(config.GroupTypes) == 0 {
		config.GroupTypes = []string{groupOkta, groupApp}
	}
	if config.MaxMembers == 0 {
		config.MaxMembers = defaultMaxMembers
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	for _, t := range config.GroupTypes {
		if t != groupOkta && t != groupApp && t != groupBuiltIn {
			return nil, fmt.Errorf("group_types: %q is not OKTA_GROUP, APP_GROUP or BUILT_IN", t)
		}
	}
	if config.OrgURL, err = parseOrgURL(config.OrgURL); err != nil {
		return nil, err
	}
	switch {
	case config.APIToken != "" && config.method() == methodPrivateKey:
		return nil, errors.New("set either an API token or a service app's client ID and private key, not both")
	case config.method() == methodPrivateKey:
		if config.ClientID == "" || config.PrivateKey == "" {
			return nil, errors.New("a service app needs both client_id and private_key")
		}
		if !strings.Contains(config.PrivateKey, "-----BEGIN ") {
			return nil, errors.New("private_key must be the key itself in PEM form")
		}
	case config.APIToken == "":
		return nil, errors.New("no Okta credentials: set api_token, or client_id and private_key")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// parseOrgURL accepts an https org root such as https://acme.okta.com and returns it without a trailing slash.
func parseOrgURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("org_url %q is not a URL", raw)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("org_url %q must use https", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("org_url %q must be the org's address alone, such as https://acme.okta.com", raw)
	}
	if u.Port() != "" {
		return "", fmt.Errorf("org_url %q must not name a port", raw)
	}
	if strings.Contains(strings.SplitN(u.Hostname(), ".", 2)[0], "-admin") {
		return "", fmt.Errorf("org_url %q is the admin console's address: use it without -admin", raw)
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// adminBase is the Admin Console address of an org on an Okta domain, such as https://acme-admin.okta.com, or "" for a custom domain, whose console address cannot be derived.
func adminBase(orgURL string) string {
	host := strings.TrimPrefix(orgURL, "https://")
	for _, domain := range []string{".okta.com", ".oktapreview.com", ".okta-emea.com", ".okta-gov.com", ".okta.mil"} {
		if sub, ok := strings.CutSuffix(host, domain); ok && sub != "" && !strings.Contains(sub, ".") {
			return "https://" + sub + "-admin" + domain
		}
	}
	return ""
}

// Validate validates the plugin configuration without calling Okta.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// group holds what is catalogued of an Okta group.
type group struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Created     string   `json:"created"`
	ObjectClass []string `json:"objectClass"`
	Profile     struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"profile"`
	Links struct {
		Source *struct {
			Href string `json:"href"`
		} `json:"source"`
	} `json:"_links"`
}

// member holds only a group member's ID, status, work email and display name: no other profile attribute is decoded.
type member struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Profile struct {
		Email       string `json:"email"`
		Login       string `json:"login"`
		DisplayName string `json:"displayName"`
		FirstName   string `json:"firstName"`
		LastName    string `json:"lastName"`
	} `json:"profile"`
}

func (m *member) email() string {
	if e := oneLine(m.Profile.Email); e != "" {
		return e
	}
	return oneLine(m.Profile.Login)
}

func (m *member) displayName() string {
	if n := oneLine(m.Profile.DisplayName); n != "" {
		return n
	}
	return oneLine(m.Profile.FirstName + " " + m.Profile.LastName)
}

// listed says whether a member counts: a deprovisioned or suspended user keeps its memberships in Okta but signs in nowhere.
func (m *member) listed() bool {
	return m.Status != "DEPROVISIONED" && m.Status != "SUSPENDED"
}

// app holds what is catalogued of an Okta application: credentials, settings and sign-on details are never decoded.
type app struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Label      string `json:"label"`
	Status     string `json:"status"`
	SignOnMode string `json:"signOnMode"`
	Created    string `json:"created"`
}

// appGroup is one group assignment of an application; its app-specific profile is never decoded.
type appGroup struct {
	ID       string `json:"id"`
	Priority *int   `json:"priority"`
}

type groupRule struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conditions struct {
		Expression struct {
			Value string `json:"value"`
		} `json:"expression"`
	} `json:"conditions"`
	Actions struct {
		AssignUserToGroups struct {
			GroupIDs []string `json:"groupIds"`
		} `json:"assignUserToGroups"`
	} `json:"actions"`
}

// discoveryScopes are the OAuth scopes a run needs.
func discoveryScopes(config *Config) []string {
	scopes := []string{scopeGroupsRead}
	if config.IncludeApps {
		scopes = append(scopes, scopeAppsRead)
	}
	if config.IncludeMembers {
		scopes = append(scopes, scopeUsersRead)
	}
	return scopes
}

func listGroups(ctx context.Context, a *api) ([]group, error) {
	return listAll[group]("listing Okta groups", func(after string) (*oktasdk.APIResponse, error) {
		req := a.sdk.GroupAPI.ListGroups(ctx).Limit(pageSize)
		if after != "" {
			req = req.After(after)
		}
		_, resp, err := req.Execute()
		return resp, err
	})
}

// listGroupMembers lists a group's members that count (see member.listed), stopping once it has more than limit of them.
func listGroupMembers(ctx context.Context, a *api, groupID string, limit int) ([]member, error) {
	pageLimit := int32(pageSize)
	if limit < pageSize {
		pageLimit = int32(max(limit, 1)) // #nosec G115 -- below pageSize
	}
	var out []member
	after := ""
	for range maxPages {
		resp, err := func() (*oktasdk.APIResponse, error) {
			req := a.sdk.GroupAPI.ListGroupUsers(ctx, groupID).Limit(pageLimit)
			if after != "" {
				req = req.After(after)
			}
			_, resp, err := req.Execute()
			return resp, err
		}()
		raw, header, err := body("listing the members of Okta group "+groupID, resp, err)
		if err != nil {
			return nil, err
		}
		var page []member
		if len(raw) > 0 {
			if err := decodeJSON(raw, &page); err != nil {
				return nil, fmt.Errorf("listing the members of Okta group %s: %w", groupID, err)
			}
		}
		for i := range page {
			if page[i].listed() {
				out = append(out, page[i])
			}
		}
		if len(out) > limit {
			return out, nil
		}
		next, ok, err := nextCursor(header)
		if err != nil {
			return nil, fmt.Errorf("listing the members of Okta group %s: %w", groupID, err)
		}
		if !ok || next == after {
			return out, nil
		}
		after = next
	}
	return out, nil
}

func listApps(ctx context.Context, a *api) ([]app, error) {
	return listAll[app]("listing Okta applications", func(after string) (*oktasdk.APIResponse, error) {
		req := a.sdk.ApplicationAPI.ListApplications(ctx).Limit(pageSize)
		if after != "" {
			req = req.After(after)
		}
		_, resp, err := req.Execute()
		return resp, err
	})
}

func listAppGroups(ctx context.Context, a *api, appID string) ([]appGroup, error) {
	return listAll[appGroup]("listing the groups of Okta application "+appID, func(after string) (*oktasdk.APIResponse, error) {
		req := a.sdk.ApplicationGroupsAPI.ListApplicationGroupAssignments(ctx, appID).Limit(pageSize)
		if after != "" {
			req = req.After(after)
		}
		_, resp, err := req.Execute()
		return resp, err
	})
}

func listGroupRules(ctx context.Context, a *api) ([]groupRule, error) {
	return listAll[groupRule]("listing Okta group rules", func(after string) (*oktasdk.APIResponse, error) {
		req := a.sdk.GroupRuleAPI.ListGroupRules(ctx).Limit(pageSize)
		if after != "" {
			req = req.After(after)
		}
		_, resp, err := req.Execute()
		return resp, err
	})
}

// Discover catalogues the org. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	a, err := newAPI(config, s.transport, "marmot-plugin-okta", discoveryScopes(config))
	if err != nil {
		return nil, err
	}
	b := newBuilder(config)

	groups, err := listGroups(ctx, a)
	if err != nil {
		return nil, err
	}
	var kept []group
	for _, g := range groups {
		if !slices.Contains(config.GroupTypes, g.Type) {
			continue
		}
		if config.Filter != nil && !pluginsdk.ShouldIncludeResource(g.Profile.Name, *config.Filter) {
			continue
		}
		if !groupIDPattern.MatchString(g.ID) {
			return nil, fmt.Errorf("listing Okta groups: %q is not an Okta group ID", g.ID)
		}
		kept = append(kept, g)
		b.groupMRN[g.ID] = config.AssetMRN(groupType, provider, g.ID)
		b.groupName[g.ID] = oneLine(g.Profile.Name)
	}

	var apps []app
	if config.IncludeApps {
		if apps, err = listApps(ctx, a); err != nil {
			return nil, err
		}
		for _, ap := range apps {
			b.appLabel[ap.ID] = oneLine(ap.Label)
		}
	}

	if config.IncludeGroupRules {
		rules, err := listGroupRules(ctx, a)
		if err != nil {
			return nil, err
		}
		b.addRules(rules)
	}

	for i := range kept {
		g := &kept[i]
		var members []member
		if config.IncludeMembers {
			if members, err = listGroupMembers(ctx, a, g.ID, config.MaxMembers+1); err != nil {
				return nil, err
			}
		}
		b.addGroup(g, members)
	}

	for i := range apps {
		ap := &apps[i]
		if ap.Status != "ACTIVE" && !config.IncludeInactiveApps {
			continue
		}
		if config.Filter != nil && !pluginsdk.ShouldIncludeResource(ap.Label, *config.Filter) {
			continue
		}
		if !appIDPattern.MatchString(ap.ID) {
			return nil, fmt.Errorf("listing Okta applications: %q is not an Okta application ID", ap.ID)
		}
		assigned, err := listAppGroups(ctx, a, ap.ID)
		if err != nil {
			return nil, err
		}
		b.addApp(ap, assigned)
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Okta discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config    *Config
	admin     string
	result    *pluginsdk.DiscoveryResult
	groupMRN  map[string]string
	groupName map[string]string
	appLabel  map[string]string
	// rulesFor holds, per target group, the "name: expression" of each active rule that assigns people to it.
	rulesFor map[string][]string
	// ruleSources holds, per target group, the catalogued groups its rules name.
	ruleSources map[string][]string
	edges       map[string]bool
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:      config,
		admin:       adminBase(config.OrgURL),
		result:      &pluginsdk.DiscoveryResult{},
		groupMRN:    map[string]string{},
		groupName:   map[string]string{},
		appLabel:    map[string]string{},
		rulesFor:    map[string][]string{},
		ruleSources: map[string][]string{},
		edges:       map[string]bool{},
	}
}

// maxRuleText bounds one rule as recorded on a group.
const maxRuleText = 1024

func (b *builder) addRules(rules []groupRule) {
	slices.SortFunc(rules, func(x, y groupRule) int { return strings.Compare(oneLine(x.Name), oneLine(y.Name)) })
	for _, r := range rules {
		if r.Status != "ACTIVE" {
			continue
		}
		text := capText(oneLine(r.Name)+": "+oneLine(r.Conditions.Expression.Value), maxRuleText)
		sources := ruleSourceGroups(r.Conditions.Expression.Value, b.groupName)
		for _, target := range r.Actions.AssignUserToGroups.GroupIDs {
			if _, ok := b.groupMRN[target]; !ok {
				continue
			}
			if !slices.Contains(b.rulesFor[target], text) {
				b.rulesFor[target] = append(b.rulesFor[target], text)
			}
			for _, src := range sources {
				if src != target && !slices.Contains(b.ruleSources[target], src) {
					b.ruleSources[target] = append(b.ruleSources[target], src)
				}
			}
		}
	}
}

var (
	// groupIDCall matches the group-ID functions of the Okta Expression Language, isMemberOfGroup and isMemberOfAnyGroup.
	groupIDCall = regexp.MustCompile(`isMemberOf(?:Any)?Group\(([^()]*)\)`)
	// groupNameCall matches isMemberOfGroupName, which names one group exactly.
	groupNameCall = regexp.MustCompile(`isMemberOfGroupName\(\s*"([^"]*)"\s*\)`)
	quoted        = regexp.MustCompile(`"([^"]*)"`)
)

// ruleSourceGroups returns the catalogued groups a rule's expression names by ID, or exactly by name. Prefix, substring and regular-expression name matches are left out, since which groups they reach depends on names at the time the rule runs.
func ruleSourceGroups(expression string, names map[string]string) []string {
	var out []string
	add := func(id string) {
		if _, ok := names[id]; ok && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, m := range groupIDCall.FindAllStringSubmatch(expression, -1) {
		for _, q := range quoted.FindAllStringSubmatch(m[1], -1) {
			add(q[1])
		}
	}
	for _, m := range groupNameCall.FindAllStringSubmatch(expression, -1) {
		var match []string
		for id, name := range names {
			if name == m[1] {
				match = append(match, id)
			}
		}
		// A name two catalogued groups share does not say which one the rule means.
		if len(match) == 1 {
			add(match[0])
		}
	}
	slices.Sort(out)
	return out
}

func (b *builder) addGroup(g *group, members []member) {
	mrn := b.groupMRN[g.ID]
	metadata := map[string]any{
		"group_id":   g.ID,
		"group_type": g.Type,
	}
	putIf(metadata, "created", g.Created)
	if len(g.ObjectClass) > 0 {
		putIf(metadata, "object_class", g.ObjectClass[0])
	}
	if g.Type == groupApp && g.Links.Source != nil {
		if id := lastSegment(g.Links.Source.Href); appIDPattern.MatchString(id) {
			metadata["source_app_id"] = id
			putIf(metadata, "source_app", b.appLabel[id])
		}
	}
	if rules := b.rulesFor[g.ID]; len(rules) > 0 {
		metadata["group_rules"] = rules
	}
	if b.config.IncludeMembers {
		var listed []string
		for i := range members {
			m := &members[i]
			if !m.listed() {
				continue
			}
			listed = append(listed, memberLine(m))
		}
		slices.Sort(listed)
		if len(listed) > b.config.MaxMembers {
			listed = listed[:b.config.MaxMembers]
			metadata["members_truncated"] = true
		}
		if len(listed) > 0 {
			metadata["members"] = listed
		}
	}
	link := ""
	if b.admin != "" {
		link = b.admin + "/admin/group/" + g.ID
		metadata["url"] = link
	}
	b.add(groupType, oneLine(g.Profile.Name), mrn, g.Profile.Description, link, metadata)
	for _, src := range b.ruleSources[g.ID] {
		b.edge(b.groupMRN[src], mrn, "FEEDS")
	}
}

// memberLine is how a member is recorded: "Display Name <work email>", or the email alone.
func memberLine(m *member) string {
	name, email := m.displayName(), m.email()
	switch {
	case name == "":
		return email
	case email == "":
		return name
	}
	return name + " <" + email + ">"
}

func (b *builder) addApp(ap *app, assigned []appGroup) {
	mrn := b.config.AssetMRN(appType, provider, ap.ID)
	metadata := map[string]any{
		"app_id": ap.ID,
		"status": ap.Status,
	}
	putIf(metadata, "app_name", oneLine(ap.Name))
	putIf(metadata, "sign_on_mode", ap.SignOnMode)
	putIf(metadata, "created", ap.Created)
	var names []string
	var sources []string
	for _, ag := range assigned {
		if name, ok := b.groupName[ag.ID]; ok {
			names = append(names, name)
			sources = append(sources, ag.ID)
		}
	}
	slices.Sort(names)
	putList(metadata, "assigned_groups", names)
	link := ""
	if b.admin != "" && ap.Name != "" {
		link = b.admin + "/admin/app/" + url.PathEscape(ap.Name) + "/instance/" + ap.ID + "/"
		metadata["url"] = link
	}
	b.add(appType, oneLine(ap.Label), mrn, "", link, metadata)
	for _, id := range sources {
		b.edge(b.groupMRN[id], mrn, "DEPENDS_ON")
	}
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == "" || target == "" || source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Okta", Icon: "okta", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
}

func lastSegment(href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	return parts[len(parts)-1]
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func putList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}
