package keycloak

// RealmFields represents Keycloak realm metadata fields
// +marmot:metadata
type RealmFields struct {
	RealmID            string   `json:"realm_id" metadata:"realm_id" description:"Keycloak's internal ID of the realm"`
	Realm              string   `json:"realm" metadata:"realm" description:"Realm name, as it appears in the realm's URLs"`
	DisplayName        string   `json:"display_name" metadata:"display_name" description:"Name the realm shows on its sign-in pages"`
	Enabled            bool     `json:"enabled" metadata:"enabled" description:"Whether people can sign in to the realm"`
	SSOSessionIdle     int      `json:"sso_session_idle_timeout" metadata:"sso_session_idle_timeout" description:"Seconds a single sign-on session lasts without activity"`
	SSOSessionMax      int      `json:"sso_session_max_lifespan" metadata:"sso_session_max_lifespan" description:"Most seconds a single sign-on session lasts"`
	AdminEventsEnabled bool     `json:"admin_events_enabled" metadata:"admin_events_enabled" description:"Whether the realm saves admin events, which the group_member_added trigger reads"`
	IdentityProviders  []string `json:"identity_providers" metadata:"identity_providers" description:"Aliases of the realm's enabled identity providers; their settings are never read"`
	URL                string   `json:"url" metadata:"url" description:"Realm settings page in the Keycloak admin console"`
}

// GroupFields represents Keycloak group metadata fields
// +marmot:metadata
type GroupFields struct {
	GroupID          string   `json:"group_id" metadata:"group_id" description:"Keycloak group ID"`
	Path             string   `json:"path" metadata:"path" description:"Full group path, such as /engineering/data, which the groups claim carries when the mapper's Full group path is on"`
	GroupName        string   `json:"group_name" metadata:"group_name" description:"Group name alone, such as data, which the groups claim carries when Full group path is off"`
	Realm            string   `json:"realm" metadata:"realm" description:"Realm the group belongs to"`
	SubGroups        []string `json:"sub_groups" metadata:"sub_groups" description:"Paths of the group's direct sub-groups"`
	RealmRoles       []string `json:"realm_roles" metadata:"realm_roles" description:"Realm roles assigned to the group"`
	ClientRoles      []string `json:"client_roles" metadata:"client_roles" description:"Client roles assigned to the group, as client ID/role"`
	AttributeKeys    []string `json:"attribute_keys" metadata:"attribute_keys" description:"Names of the group's attributes; their values are never read into the catalog"`
	Members          []string `json:"members" metadata:"members" description:"Direct members as display name and email, only when include_members is on; disabled users are left out"`
	MembersTruncated bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the group has more members than max_members"`
	URL              string   `json:"url" metadata:"url" description:"Group page in the Keycloak admin console"`
}

// ClientFields represents Keycloak client metadata fields
// +marmot:metadata
type ClientFields struct {
	ClientID       string   `json:"client_id" metadata:"client_id" description:"Client ID applications send when they sign in"`
	ID             string   `json:"id" metadata:"id" description:"Keycloak's internal ID of the client"`
	DisplayName    string   `json:"display_name" metadata:"display_name" description:"Name the client shows people, when it has one"`
	Realm          string   `json:"realm" metadata:"realm" description:"Realm the client belongs to"`
	Protocol       string   `json:"protocol" metadata:"protocol" description:"openid-connect or saml"`
	AccessType     string   `json:"access_type" metadata:"access_type" description:"public, confidential or bearer-only"`
	Enabled        bool     `json:"enabled" metadata:"enabled" description:"Whether the client can be used to sign in"`
	ServiceAccount bool     `json:"service_account" metadata:"service_account" description:"Whether the client has a service account"`
	RootURL        string   `json:"root_url" metadata:"root_url" description:"Root URL of the application"`
	RedirectURIs   []string `json:"redirect_uris" metadata:"redirect_uris" description:"Redirect URIs Keycloak accepts for the client"`
	URL            string   `json:"url" metadata:"url" description:"Client page in the Keycloak admin console"`
}

// RoleFields represents Keycloak role metadata fields
// +marmot:metadata
type RoleFields struct {
	RoleID     string   `json:"role_id" metadata:"role_id" description:"Keycloak role ID"`
	RoleName   string   `json:"role_name" metadata:"role_name" description:"Role name as tokens carry it"`
	RoleType   string   `json:"role_type" metadata:"role_type" description:"realm for a realm role, client for a client role"`
	ClientID   string   `json:"client_id" metadata:"client_id" description:"Client ID of the client a client role belongs to"`
	Realm      string   `json:"realm" metadata:"realm" description:"Realm the role belongs to"`
	Composite  bool     `json:"composite" metadata:"composite" description:"Whether holding the role also gives other roles"`
	Composites []string `json:"composites" metadata:"composites" description:"Roles a composite role gives, with client roles as client ID/role"`
	URL        string   `json:"url" metadata:"url" description:"Role page in the Keycloak admin console"`
}
