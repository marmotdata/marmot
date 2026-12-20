package ldap

// GroupFields represents LDAP group metadata fields
// +marmot:metadata
type GroupFields struct {
	DN               string   `json:"dn" metadata:"dn" description:"The group's distinguished name"`
	ObjectClass      string   `json:"object_class" metadata:"object_class" description:"The class that makes the entry a group: groupOfNames, groupOfUniqueNames or posixGroup in OpenLDAP, group in Active Directory"`
	GroupType        string   `json:"group_type" metadata:"group_type" description:"security or distribution, for an Active Directory group"`
	GroupScope       string   `json:"group_scope" metadata:"group_scope" description:"global, domain_local or universal, for an Active Directory group"`
	GIDNumber        string   `json:"gid_number" metadata:"gid_number" description:"The POSIX group ID, for a posixGroup"`
	Mail             string   `json:"mail" metadata:"mail" description:"The group's email address, when it has one"`
	ManagedBy        string   `json:"managed_by" metadata:"managed_by" description:"Display name of the group's owner, from managedBy in Active Directory or owner in OpenLDAP"`
	Members          []string `json:"members" metadata:"members" description:"Members as display name and email, only when include_members is on; nested groups are lineage rather than members"`
	MembersTruncated bool     `json:"members_truncated" metadata:"members_truncated" description:"Set when the group has more members than max_members"`
}

// OUFields represents LDAP organisational unit metadata fields
// +marmot:metadata
type OUFields struct {
	DN string `json:"dn" metadata:"dn" description:"The organisational unit's distinguished name"`
}
