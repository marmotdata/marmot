package okta

// GroupFields represents Okta group metadata fields
// +marmot:metadata
type GroupFields struct {
	GroupID          string   `json:"group_id" metadata:"group_id" description:"Okta group ID"`
	GroupType        string   `json:"group_type" metadata:"group_type" description:"OKTA_GROUP for a group managed in Okta, APP_GROUP for one imported from a directory or app, BUILT_IN for one Okta keeps itself"`
	ObjectClass      string   `json:"object_class" metadata:"object_class" description:"Kind of profile the group has, such as okta:user_group or okta:windows_security_principal"`
	SourceAppID      string   `json:"source_app_id" metadata:"source_app_id" description:"ID of the directory or app an APP_GROUP is imported from"`
	SourceApp        string   `json:"source_app" metadata:"source_app" description:"Label of the directory or app an APP_GROUP is imported from, when it is catalogued"`
	GroupRules       []string `json:"group_rules" metadata:"group_rules" description:"Active group rules that assign people to the group, as name: expression"`
	Members          []string `json:"members" metadata:"members" description:"Members as display name and work email, only when include_members is on; deprovisioned and suspended users are left out"`
	MembersTruncated bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the group has more members than max_members"`
	Created          string   `json:"created" metadata:"created" description:"When the group was created"`
	URL              string   `json:"url" metadata:"url" description:"Group page in the Okta Admin Console, for an org on an Okta domain"`
}

// AppFields represents Okta application metadata fields
// +marmot:metadata
type AppFields struct {
	AppID          string   `json:"app_id" metadata:"app_id" description:"Okta application ID"`
	AppName        string   `json:"app_name" metadata:"app_name" description:"Name of the integration the application is built on, such as salesforce or oidc_client"`
	Status         string   `json:"status" metadata:"status" description:"ACTIVE or INACTIVE"`
	SignOnMode     string   `json:"sign_on_mode" metadata:"sign_on_mode" description:"How people sign in to the application, such as SAML_2_0 or OPENID_CONNECT"`
	AssignedGroups []string `json:"assigned_groups" metadata:"assigned_groups" description:"Catalogued groups assigned to the application"`
	Created        string   `json:"created" metadata:"created" description:"When the application was created"`
	URL            string   `json:"url" metadata:"url" description:"Application page in the Okta Admin Console, for an org on an Okta domain"`
}
