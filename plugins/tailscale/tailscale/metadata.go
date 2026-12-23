package tailscale

// The structs here are both the metadata of the assets and its documentation, so the two cannot differ.

// TailnetFields are the metadata of a tailnet.
type TailnetFields struct {
	DNSName    string `json:"dns_name,omitempty" metadata:"dns_name" description:"DNS name of the tailnet, which every device name ends with"`
	Credential string `json:"credential_warning,omitempty" metadata:"credential_warning" description:"What Marmot's OAuth client may do beyond what Marmot needs. Empty when there is nothing to do"`
}

// DeviceFields are the metadata of a device.
type DeviceFields struct {
	DNSName         string   `json:"dns_name,omitempty" metadata:"dns_name" description:"Name of the device in the tailnet's DNS"`
	HostName        string   `json:"hostname,omitempty" metadata:"hostname" description:"Host name the machine gives itself, in lower case and without its domain"`
	Addresses       []string `json:"addresses,omitempty" metadata:"addresses" description:"Tailscale addresses of the device"`
	OS              string   `json:"os,omitempty" metadata:"os" description:"Operating system"`
	Owner           string   `json:"owner,omitempty" metadata:"owner" description:"Sign-in name of the person the device belongs to. Empty for a device with tags, which belongs to its tags"`
	Tags            []string `json:"tailscale_tags,omitempty" metadata:"tailscale_tags" description:"Tags the device has in Tailscale, which access rules use"`
	KeyExpires      string   `json:"key_expires,omitempty" metadata:"key_expires" description:"When the device has to sign in again to stay connected, or never when key expiry is switched off for it"`
	ClientVersion   string   `json:"client_version,omitempty" metadata:"client_version" description:"Version of Tailscale on the device"`
	UpdateAvailable bool     `json:"update_available" metadata:"update_available" description:"Whether a newer version of Tailscale is out for the device"`
	SubnetRoutes    []string `json:"subnet_routes,omitempty" metadata:"subnet_routes" description:"Networks behind the device that the tailnet can reach through it"`
	ExitNode        bool     `json:"exit_node" metadata:"exit_node" description:"Whether other devices may send their internet traffic through this one"`
	WaitingRoutes   []string `json:"routes_waiting,omitempty" metadata:"routes_waiting" description:"Routes the device offers that nobody has approved in Tailscale, so they don't work yet"`
	SSH             bool     `json:"ssh_enabled" metadata:"ssh_enabled" description:"Whether Tailscale SSH is switched on for the device"`
	BlocksIncoming  bool     `json:"blocks_incoming" metadata:"blocks_incoming" description:"Whether the device refuses every connection from the tailnet, whatever the access rules say"`
	Authorized      bool     `json:"authorized" metadata:"authorized" description:"Whether the device was approved to join the tailnet"`
	External        bool     `json:"shared_in" metadata:"shared_in" description:"Whether the device belongs to another tailnet and is shared with this one"`
	Ephemeral       bool     `json:"ephemeral" metadata:"ephemeral" description:"Whether Tailscale removes the device by itself once it goes offline"`
	Added           string   `json:"added,omitempty" metadata:"added" description:"When the device joined the tailnet"`
}

// PolicyFields are the metadata of the access policy.
type PolicyFields struct {
	NotRead     string   `json:"not_read,omitempty" metadata:"not_read" description:"What Marmot couldn't read of the policy and what to do about it. Empty when it read everything"`
	Version     string   `json:"version,omitempty" metadata:"version" description:"Mark Tailscale gives this version of the policy file. It changes whenever the file does"`
	Rules       []string `json:"rules,omitempty" metadata:"rules" description:"Who may reach what, one line for each rule. Settings of applications are left out"`
	RulesNote   string   `json:"rules_note,omitempty" metadata:"rules_note" description:"What the rules alone don't tell, such as that nobody may reach anything or that the file leaves it open"`
	SSHRules    []string `json:"ssh_rules,omitempty" metadata:"ssh_rules" description:"Who may use Tailscale SSH to which devices and as which account"`
	RuleCount   *int     `json:"rule_count,omitempty" metadata:"rule_count" description:"Number of access rules in the policy file, those past the longest list Marmot stores included"`
	TestCount   *int     `json:"test_count,omitempty" metadata:"test_count" description:"Number of tests in the policy file. Tailscale refuses a change that fails one"`
	Hosts       []string `json:"hosts,omitempty" metadata:"hosts" description:"Names the rules use for addresses and networks"`
	Groups      []string `json:"groups,omitempty" metadata:"groups" description:"Names of the groups of people the rules use. Their members are not stored"`
	Tags        []string `json:"policy_tags,omitempty" metadata:"policy_tags" description:"Tags that devices can be given"`
	Elsewhere   *bool    `json:"managed_elsewhere,omitempty" metadata:"managed_elsewhere" description:"Whether the policy file is kept outside Tailscale, such as in a Git repository, so that changes belong there"`
	ManagedLink string   `json:"managed_at,omitempty" metadata:"managed_at" description:"Where the policy file is kept"`
}
