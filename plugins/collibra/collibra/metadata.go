package collibra

// CollibraFields records where in Collibra an asset came from and what Collibra records on it. It is set on every asset this plugin sends, under the collibra key.
// +marmot:metadata
type CollibraFields struct {
	ID               string              `json:"collibra.id" metadata:"collibra.id" description:"ID of the community, domain or asset in Collibra"`
	Type             string              `json:"collibra.type" metadata:"collibra.type" description:"Collibra asset type, such as Table or Report, or Community or Domain"`
	FullName         string              `json:"collibra.full_name" metadata:"collibra.full_name" description:"Full name of the asset, unique within its domain, such as snowflake_prod>ANALYTICS>RAW>ORDERS for an asset Edge registered"`
	Domain           string              `json:"collibra.domain" metadata:"collibra.domain" description:"Domain that holds the asset"`
	Community        string              `json:"collibra.community" metadata:"collibra.community" description:"Community that holds the domain, with its parent communities, separated by slashes"`
	Status           string              `json:"collibra.status" metadata:"collibra.status" description:"Status of the asset, such as Candidate or Accepted"`
	Attributes       map[string]any      `json:"collibra.attributes" metadata:"collibra.attributes" description:"Attributes set on the asset other than its description, by attribute type name, without any whose name or value suggests a credential"`
	Responsibilities map[string][]string `json:"collibra.responsibilities" metadata:"collibra.responsibilities" description:"Users, by full name, and user groups assigned to the asset, by role, such as Owner or Steward"`
}

// CurationFields holds the owners Collibra records on an asset.
// +marmot:metadata
type CurationFields struct {
	Owners []string `json:"owners" metadata:"owners" description:"Full names of the users and names of the groups that hold a role with owner in its name on the asset. Email addresses and user IDs are never recorded"`
}
