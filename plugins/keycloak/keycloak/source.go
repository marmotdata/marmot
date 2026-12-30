// Package keycloak catalogues the realms, groups, clients and roles of a Keycloak server through its Admin REST API: groups named as Keycloak sends them in the groups claim, with their sub-groups and the roles assigned to them as lineage, clients with their roles, and composite roles with the roles they give. Users are never catalogued as assets. Its tools list and change the members of groups a runner allows, and its trigger reports people added to watched groups from the realm's admin events.
package keycloak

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

	"github.com/Nerzal/gocloak/v14"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider   = "Keycloak"
	realmType  = "Realm"
	groupType  = "Group"
	clientType = "Client"
	roleType   = "Role"

	methodClient   = "client_credentials"
	methodPassword = "password"

	groupNamePath = "path"
	groupNameName = "name"

	defaultMaxMembers = 200
)

var (
	// idPattern is the shape of the IDs Keycloak gives groups, users, clients and roles: a UUID, or for objects imported with their own IDs any similar token.
	idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	// realmPattern is the shape of a realm name as it appears in URLs.
	realmPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)
)

// builtInClients are the clients Keycloak creates in every realm.
var builtInClients = []string{"account", "account-console", "admin-cli", "broker", "realm-management", "security-admin-console"}

// Config for the Keycloak plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL   string `json:"url" label:"Keycloak URL" description:"Address of your Keycloak server, such as https://sso.example.com. Add /auth for a server that still serves under it." validate:"required"`
	Realm string `json:"realm" label:"Sign-in realm" description:"Realm the plugin signs in to, where its client or admin user lives." validate:"required"`

	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"Client ID of a confidential client with a service account in the sign-in realm."`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" label:"Client secret" description:"Secret of the service account's client." sensitive:"true"`
	Username     string `json:"username,omitempty" group:"Authentication" label:"Admin username" description:"An admin user in the sign-in realm, when no service account is set up."`
	Password     string `json:"password,omitempty" group:"Authentication" label:"Admin password" description:"The admin user's password." sensitive:"true"`

	Realms                   []string `json:"realms,omitempty" group:"Discovery" label:"Realms" description:"Realms to catalog. Defaults to the sign-in realm alone."`
	GroupName                string   `json:"group_name,omitempty" group:"Discovery" label:"Group names" description:"path names groups by full path, such as /engineering/data, and name by the group's own name, to match the Full group path setting of your groups claim mapper." default:"path" validate:"omitempty,oneof=path name"`
	IncludeIdentityProviders bool     `json:"include_identity_providers" group:"Discovery" label:"Identity providers" description:"Record the aliases of each realm's enabled identity providers. Needs the view-identity-providers role." default:"true"`
	IncludeBuiltIn           bool     `json:"include_built_in" group:"Discovery" label:"Built-in clients and roles" description:"Also catalog the clients and roles Keycloak creates in every realm, such as account and offline_access." default:"false"`
	IncludeMembers           bool     `json:"include_members" group:"Discovery" label:"Members" description:"Record each group's direct members by display name and email. Off by default." default:"false"`
	MaxMembers               int      `json:"max_members,omitempty" group:"Discovery" label:"Most members per group" description:"Most members recorded for one group; a larger group is marked as cut short." default:"200" validate:"omitempty,min=1,max=2000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Groups tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
url: "https://sso.example.com"
realm: "acme"
client_id: "marmot"
client_secret: "${KEYCLOAK_CLIENT_SECRET}"
group_name: "path"
tags:
  - "keycloak"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "keycloak",
		MarmotVersion: ">=0.13.0",
		Name:          "Keycloak",
		Description:   "Discover realms, groups, clients and roles from Keycloak, with sub-groups, role assignments and composite roles as lineage",
		Icon:          "keycloak",
		Category:      "identity",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn: []pluginsdk.SignInMethod{
			{
				ID: methodClient, Label: "Service account", Description: "Sign in as a client with a service account.",
				Fields: []string{"client_id", "client_secret"}, Required: []string{"client_id", "client_secret"},
				Recommended: 1,
			},
			{
				ID: methodPassword, Label: "Admin user", Description: "Sign in with an admin's username and password.",
				Fields: []string{"username", "password"}, Required: []string{"username", "password"},
			},
		},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(RealmFields{}, realmType, "Keycloak realm metadata fields. Identity provider settings, keys and mail server settings are never read"),
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "Keycloak group metadata fields. Attribute values are never read, and members are recorded only when include_members is on, by display name and email"),
			pluginsdk.AssetSchemaOf(ClientFields{}, clientType, "Keycloak client metadata fields. Secrets, keys and protocol mappers are never recorded"),
			pluginsdk.AssetSchemaOf(RoleFields{}, roleType, "Keycloak realm and client role metadata fields"),
		},
	}
}

// Source implements the Keycloak plugin.
type Source struct {
	// transport replaces the HTTP transport. Only tests set it.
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

// method says how the config signs in: a username chooses the admin user.
func (c *Config) method() string {
	if c.Username != "" || c.Password != "" {
		return methodPassword
	}
	return methodClient
}

// loadConfig decodes, defaults and checks a raw config without calling Keycloak. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if _, ok := rawConfig["include_identity_providers"]; !ok {
		config.IncludeIdentityProviders = true
	}
	if config.GroupName == "" {
		config.GroupName = groupNamePath
	}
	if config.MaxMembers == 0 {
		config.MaxMembers = defaultMaxMembers
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.URL, err = parseBaseURL(config.URL); err != nil {
		return nil, err
	}
	if !realmPattern.MatchString(config.Realm) {
		return nil, fmt.Errorf("realm %q is not a realm name", config.Realm)
	}
	if len(config.Realms) == 0 {
		config.Realms = []string{config.Realm}
	}
	for _, r := range config.Realms {
		if !realmPattern.MatchString(r) {
			return nil, fmt.Errorf("realms: %q is not a realm name", r)
		}
	}
	switch {
	case config.ClientID != "" && config.method() == methodPassword:
		return nil, errors.New("set either a client ID and secret or an admin username and password, not both")
	case config.method() == methodPassword:
		if config.Username == "" || config.Password == "" {
			return nil, errors.New("an admin user needs both username and password")
		}
	case config.ClientID == "" || config.ClientSecret == "":
		return nil, errors.New("no Keycloak credentials: set client_id and client_secret, or username and password")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// parseBaseURL accepts an http or https server address with an optional path such as /auth, and returns it without a trailing slash.
func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("url %q is not a URL", raw)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("url %q must use https or http", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("url %q must be the server's address alone, such as https://sso.example.com", raw)
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.Contains(path, "/realms/") || strings.HasSuffix(path, "/realms") || strings.Contains(path, "/admin") {
		return "", fmt.Errorf("url %q must be the server's address, without /realms or /admin", raw)
	}
	return u.Scheme + "://" + u.Host + path, nil
}

// Validate validates the plugin configuration without calling Keycloak.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// realmRep holds what is catalogued of a realm: keys, mail server and other settings are never decoded.
type realmRep struct {
	ID                    string `json:"id"`
	Realm                 string `json:"realm"`
	DisplayName           string `json:"displayName"`
	Enabled               bool   `json:"enabled"`
	SSOSessionIdleTimeout int    `json:"ssoSessionIdleTimeout"`
	SSOSessionMaxLifespan int    `json:"ssoSessionMaxLifespan"`
	AdminEventsEnabled    bool   `json:"adminEventsEnabled"`
}

// idpRep holds an identity provider's alias and state: its settings are never decoded.
type idpRep struct {
	Alias   string `json:"alias"`
	Enabled bool   `json:"enabled"`
}

// groupRep is a group as /groups and /groups/{id}/children send it with briefRepresentation=false. Attribute values are decoded only to take their keys.
type groupRep struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Path          string              `json:"path"`
	SubGroupCount int                 `json:"subGroupCount"`
	Attributes    map[string][]string `json:"attributes"`
	RealmRoles    []string            `json:"realmRoles"`
	ClientRoles   map[string][]string `json:"clientRoles"`
}

// person holds only a user's ID, username, name, email and state: attributes, credentials and other profile fields are never decoded.
type person struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	Email     string `json:"email"`
	Enabled   bool   `json:"enabled"`
}

func (p *person) displayName() string {
	if n := oneLine(p.FirstName + " " + p.LastName); n != "" {
		return n
	}
	return oneLine(p.Username)
}

func (p *person) email() string { return oneLine(p.Email) }

// memberLine is how a member is recorded: "Display Name <email>", or either alone.
func memberLine(p *person) string {
	name, email := p.displayName(), p.email()
	switch {
	case name == "":
		return email
	case email == "":
		return name
	}
	return name + " <" + email + ">"
}

// realmData is everything read from one realm.
type realmData struct {
	realm    realmRep
	idps     []string
	groups   []*groupNode
	clients  []*gocloak.Client
	roles    []*roleNode
	builtIns map[string]bool // client internal IDs Keycloak created itself
}

type groupNode struct {
	rep      groupRep
	parent   *groupNode
	children []*groupNode
	members  []person
}

type roleNode struct {
	role       *gocloak.Role
	client     *gocloak.Client // nil for a realm role
	composites []*gocloak.Role
	builtIn    bool
}

func (a *api) readRealm(ctx context.Context, config *Config, name string) (*realmData, error) {
	d := &realmData{builtIns: map[string]bool{}}
	if err := a.getJSON(ctx, "reading Keycloak realm "+name, name, nil, &d.realm); err != nil {
		return nil, err
	}
	if d.realm.Realm == "" {
		d.realm.Realm = name
	}
	if config.IncludeIdentityProviders {
		op := "listing the identity providers of Keycloak realm " + name
		err := pages(op, func(first, max int) (int, error) {
			var page []idpRep
			q := url.Values{"briefRepresentation": {"true"}, "first": {itoa(first)}, "max": {itoa(max)}}
			if err := a.getJSON(ctx, op, name, q, &page, "identity-provider", "instances"); err != nil {
				return 0, err
			}
			for _, p := range page {
				if p.Enabled && oneLine(p.Alias) != "" {
					d.idps = append(d.idps, oneLine(p.Alias))
				}
			}
			return len(page), nil
		})
		if err != nil {
			return nil, err
		}
		slices.Sort(d.idps)
		d.idps = slices.Compact(d.idps)
	}
	if err := a.readGroups(ctx, config, name, d); err != nil {
		return nil, err
	}
	if err := a.readClientsAndRoles(ctx, config, name, d); err != nil {
		return nil, err
	}
	return d, nil
}

// readGroups walks the group tree breadth first, reading a group's children only when Keycloak says it has some.
func (a *api) readGroups(ctx context.Context, config *Config, realm string, d *realmData) error {
	list := func(op string, path []string, parent *groupNode) ([]*groupNode, error) {
		var out []*groupNode
		err := pages(op, func(first, max int) (int, error) {
			var page []groupRep
			q := url.Values{"briefRepresentation": {"false"}, "first": {itoa(first)}, "max": {itoa(max)}}
			if err := a.getJSON(ctx, op, realm, q, &page, path...); err != nil {
				return 0, err
			}
			for i := range page {
				if !idPattern.MatchString(page[i].ID) {
					return 0, fmt.Errorf("%s: %q is not a Keycloak group ID", op, page[i].ID)
				}
				out = append(out, &groupNode{rep: page[i], parent: parent})
			}
			return len(page), nil
		})
		return out, err
	}
	top, err := list("listing the groups of Keycloak realm "+realm, []string{"groups"}, nil)
	if err != nil {
		return err
	}
	queue := top
	seen := map[string]bool{}
	for len(queue) > 0 {
		g := queue[0]
		queue = queue[1:]
		if seen[g.rep.ID] {
			continue
		}
		seen[g.rep.ID] = true
		d.groups = append(d.groups, g)
		if g.rep.SubGroupCount > 0 {
			kids, err := list("listing the sub-groups of Keycloak group "+g.rep.ID, []string{"groups", g.rep.ID, "children"}, g)
			if err != nil {
				return err
			}
			g.children = kids
			queue = append(queue, kids...)
		}
		if config.IncludeMembers {
			if g.members, err = a.listMembers(ctx, realm, g.rep.ID, config.MaxMembers+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// listMembers lists a group's enabled direct members, stopping once it has more than limit of them.
func (a *api) listMembers(ctx context.Context, realm, groupID string, limit int) ([]person, error) {
	op := "listing the members of Keycloak group " + groupID
	var out []person
	errEnough := errors.New("enough")
	err := pages(op, func(first, max int) (int, error) {
		var page []person
		q := url.Values{"briefRepresentation": {"true"}, "first": {itoa(first)}, "max": {itoa(max)}}
		if err := a.getJSON(ctx, op, realm, q, &page, "groups", groupID, "members"); err != nil {
			return 0, err
		}
		for _, p := range page {
			if p.Enabled {
				out = append(out, p)
			}
		}
		if len(out) > limit {
			return 0, errEnough
		}
		return len(page), nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, err
	}
	return out, nil
}

func (a *api) readClientsAndRoles(ctx context.Context, config *Config, realm string, d *realmData) error {
	op := "listing the clients of Keycloak realm " + realm
	err := pages(op, func(first, max int) (int, error) {
		page, err := a.kc.GetClients(ctx, a.token, realm, gocloak.GetClientsParams{First: ptr(first), Max: ptr(max)})
		if err != nil {
			return 0, wrap(op, err)
		}
		for _, c := range page {
			if c == nil || !idPattern.MatchString(str(c.ID)) {
				return 0, fmt.Errorf("%s: a client has no usable ID", op)
			}
			if isBuiltInClient(c) {
				d.builtIns[str(c.ID)] = true
			}
			d.clients = append(d.clients, c)
		}
		return len(page), nil
	})
	if err != nil {
		return err
	}

	op = "listing the realm roles of Keycloak realm " + realm
	err = pages(op, func(first, max int) (int, error) {
		page, err := a.kc.GetRealmRoles(ctx, a.token, realm, gocloak.GetRoleParams{First: ptr(first), Max: ptr(max)})
		if err != nil {
			return 0, wrap(op, err)
		}
		for _, r := range page {
			if r == nil || !idPattern.MatchString(str(r.ID)) {
				return 0, fmt.Errorf("%s: a role has no usable ID", op)
			}
			d.roles = append(d.roles, &roleNode{role: r, builtIn: isBuiltInRealmRole(d.realm.Realm, str(r.Name))})
		}
		return len(page), nil
	})
	if err != nil {
		return err
	}
	for _, c := range d.clients {
		op := "listing the roles of Keycloak client " + str(c.ID)
		err := pages(op, func(first, max int) (int, error) {
			page, err := a.kc.GetClientRoles(ctx, a.token, realm, str(c.ID), gocloak.GetRoleParams{First: ptr(first), Max: ptr(max)})
			if err != nil {
				return 0, wrap(op, err)
			}
			for _, r := range page {
				if r == nil || !idPattern.MatchString(str(r.ID)) {
					return 0, fmt.Errorf("%s: a role has no usable ID", op)
				}
				d.roles = append(d.roles, &roleNode{role: r, client: c, builtIn: d.builtIns[str(c.ID)]})
			}
			return len(page), nil
		})
		if err != nil {
			return err
		}
	}
	for _, r := range d.roles {
		if !boolOf(r.role.Composite) || (r.builtIn && !config.IncludeBuiltIn) {
			continue
		}
		comps, err := a.kc.GetCompositeRolesByRoleID(ctx, a.token, realm, str(r.role.ID))
		if err != nil {
			return wrap("listing the roles composite role "+str(r.role.ID)+" gives", err)
		}
		r.composites = comps
	}
	return nil
}

// isBuiltInClient says whether Keycloak created a client itself: the clients of every realm, and in the master realm the client of each other realm.
func isBuiltInClient(c *gocloak.Client) bool {
	return slices.Contains(builtInClients, str(c.ClientID)) || c.Attributes["realm_client"] == "true"
}

// isBuiltInRealmRole says whether Keycloak created a realm role itself.
func isBuiltInRealmRole(realm, name string) bool {
	switch name {
	case "offline_access", "uma_authorization", "default-roles-" + strings.ToLower(realm):
		return true
	}
	return realm == "master" && (name == "admin" || name == "create-realm")
}

// Discover catalogues every configured realm. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	a, err := newAPI(ctx, config, s.transport, "marmot-plugin-keycloak")
	if err != nil {
		return nil, err
	}
	b := newBuilder(config)
	for _, name := range config.Realms {
		d, err := a.readRealm(ctx, config, name)
		if err != nil {
			return nil, err
		}
		b.addRealm(d)
	}
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Keycloak discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
}

func newBuilder(config *Config) *builder {
	return &builder{config: config, result: &pluginsdk.DiscoveryResult{}, edges: map[string]bool{}}
}

// consoleURL is the admin console address of a page in a realm, reached through the sign-in realm's console.
func (b *builder) consoleURL(realm string, route ...string) string {
	parts := make([]string, len(route))
	for i, r := range route {
		parts[i] = url.PathEscape(r)
	}
	return b.config.URL + "/admin/" + url.PathEscape(b.config.Realm) + "/console/#/" + url.PathEscape(realm) + "/" + strings.Join(parts, "/")
}

// roleLabel names a role as metadata lists it: a realm role by name, a client role as client ID/role.
func roleLabel(clientID, name string) string {
	if clientID == "" {
		return name
	}
	return clientID + "/" + name
}

func (b *builder) addRealm(d *realmData) {
	realm := d.realm.Realm
	realmMRN := b.config.AssetMRN(realmType, provider, d.realm.ID)
	if d.realm.ID == "" {
		realmMRN = b.config.AssetMRN(realmType, provider, realm)
	}
	link := b.consoleURL(realm, "realm-settings")
	metadata := map[string]any{
		"realm":                    realm,
		"enabled":                  d.realm.Enabled,
		"sso_session_idle_timeout": d.realm.SSOSessionIdleTimeout,
		"sso_session_max_lifespan": d.realm.SSOSessionMaxLifespan,
		"admin_events_enabled":     d.realm.AdminEventsEnabled,
		"url":                      link,
	}
	putIf(metadata, "realm_id", d.realm.ID)
	putIf(metadata, "display_name", oneLine(d.realm.DisplayName))
	putList(metadata, "identity_providers", d.idps)
	b.add(realmType, realm, realmMRN, "", link, metadata)

	// Roles: each catalogued role by ID, and a lookup from what a group lists to that ID.
	roleMRN := map[string]string{}
	realmRoleID := map[string]string{}
	clientRoleID := map[string]map[string]string{}
	clientMRN := map[string]string{}
	for _, c := range d.clients {
		if d.builtIns[str(c.ID)] && !b.config.IncludeBuiltIn {
			continue
		}
		if b.config.Filter != nil && !pluginsdk.ShouldIncludeResource(str(c.ClientID), *b.config.Filter) {
			continue
		}
		clientMRN[str(c.ID)] = b.config.AssetMRN(clientType, provider, str(c.ID))
	}
	for _, r := range d.roles {
		if r.builtIn && !b.config.IncludeBuiltIn {
			continue
		}
		id := str(r.role.ID)
		if r.client == nil {
			roleMRN[id] = b.config.AssetMRN(roleType, provider, id)
			realmRoleID[str(r.role.Name)] = id
			continue
		}
		if _, ok := clientMRN[str(r.client.ID)]; !ok {
			continue
		}
		roleMRN[id] = b.config.AssetMRN(roleType, provider, id)
		cid := str(r.client.ClientID)
		if clientRoleID[cid] == nil {
			clientRoleID[cid] = map[string]string{}
		}
		clientRoleID[cid][str(r.role.Name)] = id
	}
	clientIDOf := map[string]string{}
	for _, c := range d.clients {
		clientIDOf[str(c.ID)] = str(c.ClientID)
	}

	// Groups.
	groupMRN := map[string]string{}
	for _, g := range d.groups {
		if b.config.Filter != nil && !pluginsdk.ShouldIncludeResource(g.rep.Path, *b.config.Filter) {
			continue
		}
		groupMRN[g.rep.ID] = b.config.AssetMRN(groupType, provider, g.rep.ID)
	}
	for _, g := range d.groups {
		mrn, ok := groupMRN[g.rep.ID]
		if !ok {
			continue
		}
		b.addGroup(realm, g, mrn)
		if g.parent == nil {
			b.edge(realmMRN, mrn, "CONTAINS")
		} else {
			b.edge(groupMRN[g.parent.rep.ID], mrn, "CONTAINS")
		}
		var roleIDs []string
		for _, name := range g.rep.RealmRoles {
			if id, ok := realmRoleID[name]; ok {
				roleIDs = append(roleIDs, id)
			}
		}
		for cid, names := range g.rep.ClientRoles {
			for _, name := range names {
				if id, ok := clientRoleID[cid][name]; ok {
					roleIDs = append(roleIDs, id)
				}
			}
		}
		slices.Sort(roleIDs)
		for _, id := range roleIDs {
			b.edge(mrn, roleMRN[id], "DEPENDS_ON")
		}
	}

	// Clients.
	for _, c := range d.clients {
		mrn, ok := clientMRN[str(c.ID)]
		if !ok {
			continue
		}
		b.addClient(realm, c, mrn)
		b.edge(realmMRN, mrn, "CONTAINS")
	}

	// Roles.
	for _, r := range d.roles {
		mrn, ok := roleMRN[str(r.role.ID)]
		if !ok {
			continue
		}
		var composites []string
		var gives []string
		for _, c := range r.composites {
			if c == nil {
				continue
			}
			label := oneLine(str(c.Name))
			if boolOf(c.ClientRole) {
				label = roleLabel(clientIDOf[str(c.ContainerID)], label)
			}
			composites = append(composites, label)
			if m, ok := roleMRN[str(c.ID)]; ok {
				gives = append(gives, m)
			}
		}
		slices.Sort(composites)
		b.addRole(realm, r, mrn, composites)
		if r.client == nil {
			b.edge(realmMRN, mrn, "CONTAINS")
		} else {
			b.edge(clientMRN[str(r.client.ID)], mrn, "CONTAINS")
		}
		slices.Sort(gives)
		for _, m := range gives {
			b.edge(mrn, m, "FEEDS")
		}
	}
}

func (b *builder) addGroup(realm string, g *groupNode, mrn string) {
	path := oneLine(g.rep.Path)
	name := oneLine(g.rep.Name)
	// The console's group route runs through every ancestor's ID.
	route := []string{g.rep.ID}
	for p := g.parent; p != nil; p = p.parent {
		route = append([]string{p.rep.ID}, route...)
	}
	link := b.consoleURL(realm, append([]string{"groups"}, route...)...)
	metadata := map[string]any{
		"group_id":   g.rep.ID,
		"path":       path,
		"group_name": name,
		"realm":      realm,
		"url":        link,
	}
	var subs []string
	for _, c := range g.children {
		subs = append(subs, oneLine(c.rep.Path))
	}
	slices.Sort(subs)
	putList(metadata, "sub_groups", subs)
	realmRoles := make([]string, 0, len(g.rep.RealmRoles))
	for _, r := range g.rep.RealmRoles {
		realmRoles = append(realmRoles, oneLine(r))
	}
	slices.Sort(realmRoles)
	putList(metadata, "realm_roles", realmRoles)
	var clientRoles []string
	for cid, names := range g.rep.ClientRoles {
		for _, n := range names {
			clientRoles = append(clientRoles, roleLabel(oneLine(cid), oneLine(n)))
		}
	}
	slices.Sort(clientRoles)
	putList(metadata, "client_roles", clientRoles)
	var keys []string
	for k := range g.rep.Attributes {
		keys = append(keys, oneLine(k))
	}
	slices.Sort(keys)
	putList(metadata, "attribute_keys", keys)
	if b.config.IncludeMembers {
		var listed []string
		for i := range g.members {
			if g.members[i].Enabled {
				listed = append(listed, memberLine(&g.members[i]))
			}
		}
		slices.Sort(listed)
		if len(listed) > b.config.MaxMembers {
			listed = listed[:b.config.MaxMembers]
			metadata["members_truncated"] = true
		}
		putList(metadata, "members", listed)
	}
	assetName := path
	if b.config.GroupName == groupNameName {
		assetName = name
	}
	b.add(groupType, assetName, mrn, "", link, metadata)
}

func (b *builder) addClient(realm string, c *gocloak.Client, mrn string) {
	id := str(c.ID)
	link := b.consoleURL(realm, "clients", id, "settings")
	access := "confidential"
	switch {
	case boolOf(c.BearerOnly):
		access = "bearer-only"
	case boolOf(c.PublicClient):
		access = "public"
	}
	metadata := map[string]any{
		"client_id":       oneLine(str(c.ClientID)),
		"id":              id,
		"realm":           realm,
		"access_type":     access,
		"enabled":         boolOf(c.Enabled),
		"service_account": boolOf(c.ServiceAccountsEnabled),
		"url":             link,
	}
	putIf(metadata, "protocol", oneLine(str(c.Protocol)))
	// A name like ${client_account} is a message key for the console, not a name.
	if n := oneLine(str(c.Name)); !strings.HasPrefix(n, "${") {
		putIf(metadata, "display_name", n)
	}
	putIf(metadata, "root_url", cleanAddress(str(c.RootURL), true))
	var uris []string
	for _, u := range c.RedirectURIs {
		if u = addressName(oneLine(u)); u != "" {
			uris = append(uris, u)
		}
	}
	slices.Sort(uris)
	putList(metadata, "redirect_uris", uris)
	b.add(clientType, oneLine(str(c.ClientID)), mrn, str(c.Description), link, metadata)
}

func (b *builder) addRole(realm string, r *roleNode, mrn string, composites []string) {
	id := str(r.role.ID)
	name := oneLine(str(r.role.Name))
	metadata := map[string]any{
		"role_id":   id,
		"role_name": name,
		"realm":     realm,
		"composite": boolOf(r.role.Composite),
	}
	assetName := name
	var link string
	if r.client == nil {
		metadata["role_type"] = "realm"
		link = b.consoleURL(realm, "roles", id, "details")
	} else {
		cid := oneLine(str(r.client.ClientID))
		metadata["role_type"] = "client"
		metadata["client_id"] = cid
		assetName = roleLabel(cid, name)
		link = b.consoleURL(realm, "clients", str(r.client.ID), "roles", id, "details")
	}
	metadata["url"] = link
	putList(metadata, "composites", composites)
	desc := str(r.role.Description)
	if strings.HasPrefix(desc, "${") {
		desc = ""
	}
	b.add(roleType, assetName, mrn, desc, link, metadata)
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Keycloak", Icon: "keycloak", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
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
