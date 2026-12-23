package cloudflare

// The structs here are both the metadata of the assets and its documentation, so the two cannot differ.

// ZoneFields are the metadata of a zone.
type ZoneFields struct {
	Status string `json:"status,omitempty" metadata:"status" description:"State of the domain in Cloudflare. Its records are in use only when it is active"`
	Kind   string `json:"zone_type,omitempty" metadata:"zone_type" description:"How Cloudflare serves the domain: full, partial, secondary or internal"`
	Plan   string `json:"plan,omitempty" metadata:"plan" description:"Cloudflare plan of the domain"`
	Paused bool   `json:"paused" metadata:"paused" description:"Whether Cloudflare is paused for the domain, so that it answers DNS and protects nothing"`
}

// RecordFields are the metadata of a DNS record.
type RecordFields struct {
	HostName string   `json:"hostname" metadata:"hostname" description:"Full name the record answers for. A name that starts with * answers for all names below it that have no record of their own"`
	Kind     string   `json:"record_type" metadata:"record_type" description:"Type of the record, such as A, AAAA or CNAME"`
	Content  []string `json:"content" metadata:"content" description:"What the record says, with one entry for each record of this name and type"`
	Proxied  bool     `json:"proxied" metadata:"proxied" description:"Whether visitors go through Cloudflare. If not, they go straight to the address, which is then public"`
	TTL      int      `json:"ttl_seconds,omitempty" metadata:"ttl_seconds" description:"How long others may remember the record, in seconds. Empty when Cloudflare decides"`
	Tags     []string `json:"cloudflare_tags,omitempty" metadata:"cloudflare_tags" description:"Tags the record has in Cloudflare"`
	Who      string   `json:"who_can_reach,omitempty" metadata:"who_can_reach" description:"Who can reach what the name leads to from the internet: anyone, anyone for part of it, anyone who signs in, only who Access lets in, only your own network, nobody or unknown. Only for A, AAAA and CNAME records"`
	Why      string   `json:"why,omitempty" metadata:"why" description:"What decides who can reach it"`
}

// TunnelFields are the metadata of a tunnel.
type TunnelFields struct {
	ID         string   `json:"tunnel_id" metadata:"tunnel_id" description:"Id of the tunnel, which DNS records use to point at it"`
	Status     string   `json:"status,omitempty" metadata:"status" description:"State Cloudflare reports: healthy, degraded, down, or inactive when it never ran"`
	Configured string   `json:"configured" metadata:"configured" description:"Where it is set what the tunnel publishes: in Cloudflare, or in a file on the machine it runs on, which Marmot can't see"`
	Versions   []string `json:"connector_versions,omitempty" metadata:"connector_versions" description:"Versions of cloudflared that connect the tunnel at the moment"`
}

// RouteFields are the metadata of a tunnel route.
type RouteFields struct {
	HostName string   `json:"hostname" metadata:"hostname" description:"Name the tunnel publishes. A name that starts with * stands for all names below it, and * alone for every name without a route of its own"`
	Tunnel   string   `json:"tunnel" metadata:"tunnel" description:"Name of the tunnel"`
	LeadsTo  []string `json:"leads_to" metadata:"leads_to" description:"Services the name leads to, as the machine that runs the tunnel reaches them"`
	Targets  []string `json:"targets,omitempty" metadata:"targets" description:"The same services as host and port"`
	Who      string   `json:"who_can_reach" metadata:"who_can_reach" description:"Who can reach the service from the internet by this name: anyone, anyone for part of it, anyone who signs in, only who Access lets in, nobody or unknown"`
	Why      string   `json:"why,omitempty" metadata:"why" description:"What decides who can reach it"`
}

// ApplicationFields are the metadata of an Access application.
type ApplicationFields struct {
	Kind     string   `json:"application_type" metadata:"application_type" description:"Type of the application, such as self_hosted"`
	Covers   []string `json:"covers" metadata:"covers" description:"Names, and paths of them, that visitors get to only through Access"`
	Public   []string `json:"public_paths,omitempty" metadata:"public_paths" description:"Paths everyone can reach without signing in"`
	Policies []string `json:"policies,omitempty" metadata:"policies" description:"Policies in their order, each with what it does and the kinds of conditions it has. Whom they name is left out"`
	Who      string   `json:"who_can_reach" metadata:"who_can_reach" description:"Whom the application lets in: anyone, anyone for part of it, anyone who signs in, only who Access lets in, nobody or unknown"`
}
