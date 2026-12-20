package entraid

// GroupFields represents Entra ID group metadata fields
// +marmot:metadata
type GroupFields struct {
	ObjectID                 string   `json:"object_id" metadata:"object_id" description:"The group's object ID, which Entra sends in the groups claim by default"`
	GroupType                string   `json:"group_type" metadata:"group_type" description:"Security, Mail-enabled security or Microsoft 365"`
	Membership               string   `json:"membership" metadata:"membership" description:"Assigned when people are added manually, Dynamic when a membership rule adds them"`
	MembershipRule           string   `json:"membership_rule" metadata:"membership_rule" description:"The rule that decides who is in a dynamic group"`
	MembershipRulePaused     bool     `json:"membership_rule_paused" metadata:"membership_rule_paused" description:"Set when the dynamic membership rule is paused"`
	MailEnabled              bool     `json:"mail_enabled" metadata:"mail_enabled" description:"Whether the group has a mailbox or receives mail"`
	Mail                     string   `json:"mail" metadata:"mail" description:"The group's email address, when it has one"`
	OnPremisesSync           bool     `json:"on_premises_sync" metadata:"on_premises_sync" description:"Set when the group is synced from on-premises Active Directory, which then owns its members"`
	OnPremisesSamAccountName string   `json:"on_premises_sam_account_name" metadata:"on_premises_sam_account_name" description:"The synced group's account name, which Entra can send in the groups claim in place of the object ID"`
	Visibility               string   `json:"visibility" metadata:"visibility" description:"Public, Private or HiddenMembership, for Microsoft 365 groups"`
	Members                  []string `json:"members" metadata:"members" description:"Direct members who are people, as display name and work email, only when include_members is on"`
	MembersTruncated         bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the group has more members than max_members"`
	Created                  string   `json:"created" metadata:"created" description:"When the group was created"`
	URL                      string   `json:"url" metadata:"url" description:"The group's page in the Azure portal"`
}

// ApplicationFields represents Entra ID enterprise application metadata fields
// +marmot:metadata
type ApplicationFields struct {
	ObjectID           string   `json:"object_id" metadata:"object_id" description:"Object ID of the enterprise application (service principal)"`
	AppID              string   `json:"app_id" metadata:"app_id" description:"Application (client) ID of the app it signs people in to"`
	SignInAudience     string   `json:"sign_in_audience" metadata:"sign_in_audience" description:"Which accounts can sign in, such as AzureADMyOrg or AzureADMultipleOrgs"`
	AssignmentRequired bool     `json:"assignment_required" metadata:"assignment_required" description:"Whether people need to be assigned to the application before they can sign in"`
	AssignedGroups     []string `json:"assigned_groups" metadata:"assigned_groups" description:"Catalogued groups assigned to the application"`
	URL                string   `json:"url" metadata:"url" description:"The enterprise application's page in the Azure portal"`
}

// AdministrativeUnitFields represents Entra ID administrative unit metadata fields
// +marmot:metadata
type AdministrativeUnitFields struct {
	ObjectID       string `json:"object_id" metadata:"object_id" description:"The administrative unit's object ID"`
	Membership     string `json:"membership" metadata:"membership" description:"Assigned or Dynamic"`
	MembershipRule string `json:"membership_rule" metadata:"membership_rule" description:"The rule that decides the members of a dynamic administrative unit"`
	Visibility     string `json:"visibility" metadata:"visibility" description:"HiddenMembership when only its admins can see its members"`
}
