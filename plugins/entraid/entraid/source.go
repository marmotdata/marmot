// Package entraid catalogues the groups, enterprise applications and, when asked for, administrative units of a Microsoft Entra ID tenant through Microsoft Graph: groups with their kind and membership rule and, when asked for, their members by display name and work email, with nested groups and application assignments as lineage. Users are never catalogued as assets. Its tools list and change the members of groups a runner allows, and its trigger reports people added to watched groups.
package entraid

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/microsoftgraph/msgraph-sdk-go/directory"
	"github.com/microsoftgraph/msgraph-sdk-go/groups"
	"github.com/microsoftgraph/msgraph-sdk-go/models"
	"github.com/microsoftgraph/msgraph-sdk-go/serviceprincipals"
	"github.com/rs/zerolog/log"
)

const (
	provider  = "Entra ID"
	groupType = "Group"
	appType   = "Application"
	auType    = "AdministrativeUnit"

	defaultAuthorityHost = "login.microsoftonline.com"
	defaultGraphHost     = "graph.microsoft.com"

	defaultMaxMembers = 200
	maxMaxMembers     = 2000

	// enterpriseAppTag marks the service principals the Entra admin center lists as enterprise applications.
	enterpriseAppTag = "WindowsAzureActiveDirectoryIntegratedApp"
)

// Ways the plugin signs in.
const (
	signInSecret      = "secret"
	signInCertificate = "certificate"
	signInFederated   = "marmot"
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant ID.
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// Config for the Entra ID plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`
	pluginsdk.Federation `json:",inline"`

	TenantID          string `json:"tenant_id" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com." validate:"required"`
	ClientID          string `json:"client_id" label:"Client ID" description:"The application (client) ID of the app registration Marmot signs in as." validate:"required"`
	ClientSecret      string `json:"client_secret,omitempty" group:"Authentication" label:"Client secret" description:"A client secret of the app registration." sensitive:"true"`
	ClientCertificate string `json:"client_certificate,omitempty" group:"Authentication" label:"Client certificate" description:"A certificate of the app registration with its unencrypted private key, both in PEM form." sensitive:"true"`

	AuthorityHost string `json:"authority_host,omitempty" group:"Advanced" label:"Sign-in host" description:"The Entra sign-in host of the tenant's cloud, such as login.microsoftonline.us for US Government." default:"login.microsoftonline.com"`
	GraphHost     string `json:"graph_host,omitempty" group:"Advanced" label:"Graph host" description:"The Microsoft Graph host of the tenant's cloud, such as graph.microsoft.us or dod-graph.microsoft.us." default:"graph.microsoft.com"`

	IncludeApplications        bool `json:"include_applications" group:"Discovery" label:"Enterprise applications" description:"Catalog enterprise applications, with the groups assigned to each as lineage." default:"true"`
	IncludeAdministrativeUnits bool `json:"include_administrative_units" group:"Discovery" label:"Administrative units" description:"Catalog administrative units as containers of their groups. Needs the AdministrativeUnit.Read.All permission." default:"false"`
	IncludeMembers             bool `json:"include_members" group:"Discovery" label:"Members" description:"Record the people in each group by display name and work email. Off by default." default:"false"`
	MaxMembers                 int  `json:"max_members,omitempty" group:"Discovery" label:"Most members per group" description:"Most members recorded for one group; a larger group is marked as cut short." default:"200" validate:"omitempty,min=1,max=2000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Groups tools may read and change. Tools run only in a runner that allows them."`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${ENTRA_CLIENT_SECRET}"
include_members: false
tags:
  - "entra"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	ids := []string{"tenant_id", "client_id"}
	return pluginsdk.Meta{
		ID:            "entraid",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Microsoft Entra ID",
		Description:   "Discover groups and enterprise applications from Microsoft Entra ID, with nested groups and application assignments as lineage",
		Icon:          "entraid",
		Category:      "identity",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn: []pluginsdk.SignInMethod{
			pluginsdk.AzureIdentitySignInAt(""),
			{
				ID: signInSecret, Label: "Client secret", Description: "Paste the app registration's tenant ID, client ID and a client secret.",
				Fields: append(slices.Clone(ids), "client_secret"), Required: append(slices.Clone(ids), "client_secret"),
			},
			{
				ID: signInCertificate, Label: "Client certificate", Description: "Sign in with a certificate uploaded to the app registration.",
				Fields: append(slices.Clone(ids), "client_certificate"), Required: append(slices.Clone(ids), "client_certificate"),
			},
		},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "Entra ID group metadata fields. Members are recorded only when include_members is on, by display name and work email"),
			pluginsdk.AssetSchemaOf(ApplicationFields{}, appType, "Entra ID enterprise application metadata fields. Credentials, secrets, certificates and keys are never read"),
			pluginsdk.AssetSchemaOf(AdministrativeUnitFields{}, auType, "Entra ID administrative unit metadata fields"),
		},
	}
}

// Source implements the Entra ID plugin.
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

// signIn says how the config signs in: a client secret, a certificate, or else Marmot's identity through the app registration's federated credential.
func (c *Config) signIn() string {
	switch {
	case c.ClientSecret != "":
		return signInSecret
	case c.ClientCertificate != "":
		return signInCertificate
	}
	return signInFederated
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// loadConfig decodes, defaults and checks a raw config without calling Entra ID. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, *nationalCloud, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if _, ok := rawConfig["include_applications"]; !ok {
		config.IncludeApplications = true
	}
	if config.MaxMembers == 0 {
		config.MaxMembers = defaultMaxMembers
	}
	config.AuthorityHost = strings.ToLower(strings.TrimSpace(config.AuthorityHost))
	config.GraphHost = strings.ToLower(strings.TrimSpace(config.GraphHost))
	if config.AuthorityHost == "" {
		config.AuthorityHost = defaultAuthorityHost
	}
	if config.GraphHost == "" {
		config.GraphHost = defaultGraphHost
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, nil, err
	}
	nc, err := cloudOf(config.AuthorityHost, config.GraphHost)
	if err != nil {
		field := "authority_host"
		if strings.HasPrefix(err.Error(), "graph_host") {
			field = "graph_host"
		}
		return nil, nil, fieldError(field, err.Error())
	}
	if !tenantPattern.MatchString(config.TenantID) {
		return nil, nil, fieldError("tenant_id", "tenant_id must be the tenant's ID or one of its domains")
	}
	if !uuidPattern.MatchString(config.ClientID) {
		return nil, nil, fieldError("client_id", "client_id must be the application (client) ID, a UUID")
	}
	switch {
	case config.ClientSecret != "" && config.ClientCertificate != "":
		return nil, nil, fieldError("client_certificate", "set either a client secret or a client certificate, not both")
	case config.ClientCertificate != "":
		if !strings.Contains(config.ClientCertificate, "-----BEGIN CERTIFICATE-----") || !strings.Contains(config.ClientCertificate, "PRIVATE KEY-----") {
			return nil, nil, fieldError("client_certificate", "client_certificate must hold the certificate and its private key in PEM form")
		}
	case config.ClientSecret == "" && !uuidPattern.MatchString(config.TenantID):
		return nil, nil, fieldError("tenant_id", "signing in with Marmot's identity needs the tenant's UUID")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, nil, err
	}
	return config, nc, nil
}

// Validate validates the plugin configuration without calling Entra ID.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, nc, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if config.signIn() != signInFederated {
		pluginsdk.SetAudience(rawConfig, "")
		return rawConfig, nil
	}
	// Each of Entra's clouds expects its own token exchange audience; Federate keeps one it knows and checks the IDs.
	pluginsdk.SetAudience(rawConfig, nc.audience)
	creds := &pluginsdk.AzureCredentials{TenantID: config.TenantID, ClientID: config.ClientID}
	if err := creds.Federate(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

var groupSelect = []string{"id", "displayName", "description", "groupTypes", "securityEnabled", "mailEnabled", "mail", "membershipRule", "membershipRuleProcessingState", "onPremisesSyncEnabled", "onPremisesSamAccountName", "visibility", "createdDateTime"}

func (g *graphClient) base(config *Config) string { return "https://" + config.GraphHost + "/v1.0" }

func listGroups(ctx context.Context, g *graphClient, config *Config) ([]models.Groupable, error) {
	q := &groups.GroupsRequestBuilderGetRequestConfiguration{QueryParameters: &groups.GroupsRequestBuilderGetQueryParameters{Select: groupSelect, Top: ptr(int32(pageSize))}}
	return listAll[models.Groupable]("listing Entra ID groups", g.base(config),
		func() (models.GroupCollectionResponseable, error) { return g.sdk.Groups().Get(ctx, q) },
		func(link string) (models.GroupCollectionResponseable, error) {
			return g.sdk.Groups().WithUrl(link).Get(ctx, nil)
		})
}

// listNestedGroups lists the groups that are direct members of a group.
func listNestedGroups(ctx context.Context, g *graphClient, config *Config, groupID string) ([]models.Groupable, error) {
	b := g.sdk.Groups().ByGroupId(groupID).Members().GraphGroup()
	q := &groups.ItemMembersGraphGroupRequestBuilderGetRequestConfiguration{Headers: eventual(), QueryParameters: &groups.ItemMembersGraphGroupRequestBuilderGetQueryParameters{Select: []string{"id"}, Top: ptr(int32(pageSize)), Count: ptr(true)}}
	return listAll[models.Groupable]("listing the groups in Entra ID group "+groupID, g.base(config),
		func() (models.GroupCollectionResponseable, error) { return b.Get(ctx, q) },
		func(link string) (models.GroupCollectionResponseable, error) {
			return b.WithUrl(link).Get(ctx, &groups.ItemMembersGraphGroupRequestBuilderGetRequestConfiguration{Headers: eventual()})
		})
}

// memberSelect is every property of a person the plugin reads: no phone, manager, job title, employee ID or any other profile field.
var memberSelect = []string{"id", "displayName", "userPrincipalName", "mail"}

// listMemberUsers lists the people who are direct members of a group, stopping once it has more than limit of them.
func listMemberUsers(ctx context.Context, g *graphClient, config *Config, groupID string, limit int) ([]models.Userable, error) {
	b := g.sdk.Groups().ByGroupId(groupID).Members().GraphUser()
	top := int32(min(limit, pageSize)) // #nosec G115 -- at most pageSize
	q := &groups.ItemMembersGraphUserRequestBuilderGetRequestConfiguration{Headers: eventual(), QueryParameters: &groups.ItemMembersGraphUserRequestBuilderGetQueryParameters{Select: memberSelect, Top: &top, Count: ptr(true)}}
	return listUpTo[models.Userable]("listing the members of Entra ID group "+groupID, g.base(config), limit,
		func() (models.UserCollectionResponseable, error) { return b.Get(ctx, q) },
		func(link string) (models.UserCollectionResponseable, error) {
			return b.WithUrl(link).Get(ctx, &groups.ItemMembersGraphUserRequestBuilderGetRequestConfiguration{Headers: eventual()})
		})
}

// appSelect leaves out every credential property: keyCredentials, passwordCredentials and the token signing settings are never asked for.
var appSelect = []string{"id", "appId", "displayName", "description", "appRoleAssignmentRequired", "signInAudience", "servicePrincipalType", "tags"}

func listApps(ctx context.Context, g *graphClient, config *Config) ([]models.ServicePrincipalable, error) {
	q := &serviceprincipals.ServicePrincipalsRequestBuilderGetRequestConfiguration{QueryParameters: &serviceprincipals.ServicePrincipalsRequestBuilderGetQueryParameters{Select: appSelect, Top: ptr(int32(pageSize))}}
	return listAll[models.ServicePrincipalable]("listing Entra ID enterprise applications", g.base(config),
		func() (models.ServicePrincipalCollectionResponseable, error) {
			return g.sdk.ServicePrincipals().Get(ctx, q)
		},
		func(link string) (models.ServicePrincipalCollectionResponseable, error) {
			return g.sdk.ServicePrincipals().WithUrl(link).Get(ctx, nil)
		})
}

func listAppAssignments(ctx context.Context, g *graphClient, config *Config, spID string) ([]models.AppRoleAssignmentable, error) {
	b := g.sdk.ServicePrincipals().ByServicePrincipalId(spID).AppRoleAssignedTo()
	q := &serviceprincipals.ItemAppRoleAssignedToRequestBuilderGetRequestConfiguration{QueryParameters: &serviceprincipals.ItemAppRoleAssignedToRequestBuilderGetQueryParameters{Select: []string{"principalId", "principalType"}, Top: ptr(int32(pageSize))}}
	return listAll[models.AppRoleAssignmentable]("listing the assignments of Entra ID enterprise application "+spID, g.base(config),
		func() (models.AppRoleAssignmentCollectionResponseable, error) { return b.Get(ctx, q) },
		func(link string) (models.AppRoleAssignmentCollectionResponseable, error) {
			return b.WithUrl(link).Get(ctx, nil)
		})
}

func listAdminUnits(ctx context.Context, g *graphClient, config *Config) ([]models.AdministrativeUnitable, error) {
	b := g.sdk.Directory().AdministrativeUnits()
	q := &directory.AdministrativeUnitsRequestBuilderGetRequestConfiguration{QueryParameters: &directory.AdministrativeUnitsRequestBuilderGetQueryParameters{Select: []string{"id", "displayName", "description", "membershipType", "membershipRule", "visibility"}, Top: ptr(int32(pageSize))}}
	return listAll[models.AdministrativeUnitable]("listing Entra ID administrative units", g.base(config),
		func() (models.AdministrativeUnitCollectionResponseable, error) { return b.Get(ctx, q) },
		func(link string) (models.AdministrativeUnitCollectionResponseable, error) {
			return b.WithUrl(link).Get(ctx, nil)
		})
}

func listAdminUnitGroups(ctx context.Context, g *graphClient, config *Config, auID string) ([]models.Groupable, error) {
	b := g.sdk.Directory().AdministrativeUnits().ByAdministrativeUnitId(auID).Members().GraphGroup()
	q := &directory.AdministrativeUnitsItemMembersGraphGroupRequestBuilderGetRequestConfiguration{Headers: eventual(), QueryParameters: &directory.AdministrativeUnitsItemMembersGraphGroupRequestBuilderGetQueryParameters{Select: []string{"id"}, Top: ptr(int32(pageSize)), Count: ptr(true)}}
	return listAll[models.Groupable]("listing the groups in Entra ID administrative unit "+auID, g.base(config),
		func() (models.GroupCollectionResponseable, error) { return b.Get(ctx, q) },
		func(link string) (models.GroupCollectionResponseable, error) {
			return b.WithUrl(link).Get(ctx, &directory.AdministrativeUnitsItemMembersGraphGroupRequestBuilderGetRequestConfiguration{Headers: eventual()})
		})
}

// groupKind is what decides how a group is catalogued and whether tools may change it.
type groupKind struct {
	unified, security, mail, dynamic, synced bool
}

func kindOf(g models.Groupable) groupKind {
	return groupKind{
		unified:  slices.Contains(g.GetGroupTypes(), "Unified"),
		security: boolOf(g.GetSecurityEnabled()),
		mail:     boolOf(g.GetMailEnabled()),
		dynamic:  slices.Contains(g.GetGroupTypes(), "DynamicMembership"),
		synced:   boolOf(g.GetOnPremisesSyncEnabled()),
	}
}

// label names the kind as the Entra admin center does; a distribution list, which is neither a security nor a Microsoft 365 group, gives "".
func (k groupKind) label() string {
	switch {
	case k.unified:
		return "Microsoft 365"
	case k.security && k.mail:
		return "Mail-enabled security"
	case k.security:
		return "Security"
	}
	return ""
}

// Discover catalogues the tenant. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, nc, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	g, err := newGraph(ctx, config, s, "marmot-plugin-entraid")
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, nc)

	all, err := listGroups(ctx, g, config)
	if err != nil {
		return nil, err
	}
	var kept []models.Groupable
	for _, grp := range all {
		id := str(grp.GetId())
		if kindOf(grp).label() == "" {
			continue
		}
		if config.Filter != nil && !pluginsdk.ShouldIncludeResource(str(grp.GetDisplayName()), *config.Filter) {
			continue
		}
		if !uuidPattern.MatchString(id) {
			return nil, fmt.Errorf("listing Entra ID groups: %q is not an object ID", id)
		}
		kept = append(kept, grp)
		b.groupMRN[strings.ToLower(id)] = config.AssetMRN(groupType, provider, id)
		b.groupName[strings.ToLower(id)] = oneLine(str(grp.GetDisplayName()))
	}

	for _, grp := range kept {
		id := str(grp.GetId())
		var nested []models.Groupable
		// A Microsoft 365 group holds only people, and Graph refuses the group cast on one.
		if !kindOf(grp).unified {
			if nested, err = listNestedGroups(ctx, g, config, id); err != nil {
				return nil, err
			}
		}
		var members []models.Userable
		if config.IncludeMembers {
			if members, err = listMemberUsers(ctx, g, config, id, config.MaxMembers+1); err != nil {
				return nil, err
			}
		}
		b.addGroup(grp, nested, members)
	}

	if config.IncludeApplications {
		apps, err := listApps(ctx, g, config)
		if err != nil {
			return nil, err
		}
		for _, sp := range apps {
			if !slices.Contains(sp.GetTags(), enterpriseAppTag) || str(sp.GetServicePrincipalType()) != "Application" {
				continue
			}
			if config.Filter != nil && !pluginsdk.ShouldIncludeResource(str(sp.GetDisplayName()), *config.Filter) {
				continue
			}
			id := str(sp.GetId())
			if !uuidPattern.MatchString(id) {
				return nil, fmt.Errorf("listing Entra ID enterprise applications: %q is not an object ID", id)
			}
			assigned, err := listAppAssignments(ctx, g, config, id)
			if err != nil {
				return nil, err
			}
			b.addApp(sp, assigned)
		}
	}

	if config.IncludeAdministrativeUnits {
		units, err := listAdminUnits(ctx, g, config)
		if err != nil {
			return nil, err
		}
		for _, au := range units {
			id := str(au.GetId())
			if !uuidPattern.MatchString(id) {
				return nil, fmt.Errorf("listing Entra ID administrative units: %q is not an object ID", id)
			}
			members, err := listAdminUnitGroups(ctx, g, config, id)
			if err != nil {
				return nil, err
			}
			b.addAdminUnit(au, members)
		}
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Entra ID discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	portal string
	result *pluginsdk.DiscoveryResult
	// groupMRN and groupName are keyed by lower-cased object ID.
	groupMRN  map[string]string
	groupName map[string]string
	edges     map[string]bool
}

func newBuilder(config *Config, nc *nationalCloud) *builder {
	return &builder{
		config:    config,
		portal:    "https://" + nc.portal,
		result:    &pluginsdk.DiscoveryResult{},
		groupMRN:  map[string]string{},
		groupName: map[string]string{},
		edges:     map[string]bool{},
	}
}

func (b *builder) addGroup(g models.Groupable, nested []models.Groupable, members []models.Userable) {
	id := str(g.GetId())
	mrn := b.groupMRN[strings.ToLower(id)]
	k := kindOf(g)
	metadata := map[string]any{
		"object_id":        id,
		"group_type":       k.label(),
		"membership":       "Assigned",
		"mail_enabled":     k.mail,
		"on_premises_sync": k.synced,
	}
	if k.dynamic {
		metadata["membership"] = "Dynamic"
		putIf(metadata, "membership_rule", capText(oneLine(str(g.GetMembershipRule())), 4096))
		if str(g.GetMembershipRuleProcessingState()) == "Paused" {
			metadata["membership_rule_paused"] = true
		}
	}
	putIf(metadata, "mail", oneLine(str(g.GetMail())))
	if k.synced {
		putIf(metadata, "on_premises_sam_account_name", oneLine(str(g.GetOnPremisesSamAccountName())))
	}
	putIf(metadata, "visibility", str(g.GetVisibility()))
	if c := g.GetCreatedDateTime(); c != nil {
		metadata["created"] = c.UTC().Format(time.RFC3339)
	}
	if b.config.IncludeMembers {
		var listed []string
		for _, m := range members {
			if line := memberLine(m); line != "" {
				listed = append(listed, line)
			}
		}
		slices.Sort(listed)
		listed = slices.Compact(listed)
		if len(listed) > b.config.MaxMembers {
			listed = listed[:b.config.MaxMembers]
			metadata["members_truncated"] = true
		}
		putList(metadata, "members", listed)
	}
	link := b.portal + "/#view/Microsoft_AAD_IAM/GroupDetailsMenuBlade/~/Overview/groupId/" + id
	metadata["url"] = link
	b.add(groupType, oneLine(str(g.GetDisplayName())), mrn, str(g.GetDescription()), link, metadata)
	// A member group feeds the group it is in: its people get what the parent gives.
	for _, n := range nested {
		b.edge(b.groupMRN[strings.ToLower(str(n.GetId()))], mrn, "FEEDS")
	}
}

// email is a member's work email: mail, else the user principal name they sign in with.
func email(u models.Userable) string {
	if m := oneLine(str(u.GetMail())); m != "" {
		return m
	}
	return oneLine(str(u.GetUserPrincipalName()))
}

// memberLine is how a member is recorded: "Display Name <work email>", or either alone.
func memberLine(u models.Userable) string {
	name, mail := oneLine(str(u.GetDisplayName())), email(u)
	switch {
	case name == "":
		return mail
	case mail == "":
		return name
	}
	return name + " <" + mail + ">"
}

func (b *builder) addApp(sp models.ServicePrincipalable, assigned []models.AppRoleAssignmentable) {
	id := str(sp.GetId())
	mrn := b.config.AssetMRN(appType, provider, id)
	metadata := map[string]any{
		"object_id":           id,
		"assignment_required": boolOf(sp.GetAppRoleAssignmentRequired()),
	}
	putIf(metadata, "app_id", str(sp.GetAppId()))
	putIf(metadata, "sign_in_audience", str(sp.GetSignInAudience()))
	var names, sources []string
	for _, a := range assigned {
		if str(a.GetPrincipalType()) != "Group" || a.GetPrincipalId() == nil {
			continue
		}
		gid := strings.ToLower(a.GetPrincipalId().String())
		if name, ok := b.groupName[gid]; ok && !slices.Contains(sources, gid) {
			names = append(names, name)
			sources = append(sources, gid)
		}
	}
	slices.Sort(names)
	putList(metadata, "assigned_groups", names)
	link := b.portal + "/#view/Microsoft_AAD_IAM/ManagedAppMenuBlade/~/Overview/objectId/" + id
	if appID := str(sp.GetAppId()); uuidPattern.MatchString(appID) {
		link += "/appId/" + appID
	}
	metadata["url"] = link
	b.add(appType, oneLine(str(sp.GetDisplayName())), mrn, str(sp.GetDescription()), link, metadata)
	for _, gid := range sources {
		b.edge(b.groupMRN[gid], mrn, "DEPENDS_ON")
	}
}

func (b *builder) addAdminUnit(au models.AdministrativeUnitable, members []models.Groupable) {
	id := str(au.GetId())
	mrn := b.config.AssetMRN(auType, provider, id)
	metadata := map[string]any{"object_id": id, "membership": "Assigned"}
	if strings.EqualFold(str(au.GetMembershipType()), "Dynamic") {
		metadata["membership"] = "Dynamic"
		putIf(metadata, "membership_rule", capText(oneLine(str(au.GetMembershipRule())), 4096))
	}
	putIf(metadata, "visibility", str(au.GetVisibility()))
	b.add(auType, oneLine(str(au.GetDisplayName())), mrn, str(au.GetDescription()), "", metadata)
	for _, m := range members {
		b.edge(mrn, b.groupMRN[strings.ToLower(str(m.GetId()))], "CONTAINS")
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Azure portal", Icon: "azure", URL: link}}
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
