package zulip

// OrganizationFields represents Zulip organization metadata fields
// +marmot:metadata
type OrganizationFields struct {
	Name string `json:"name" metadata:"name" description:"Organization name"`
	Host string `json:"host" metadata:"host" description:"Host name of the organization's Zulip address"`
	URL  string `json:"url" metadata:"url" description:"Organization URL in Zulip"`
}

// ChannelFields represents Zulip channel metadata fields
// +marmot:metadata
type ChannelFields struct {
	ChannelID    int64  `json:"channel_id" metadata:"channel_id" description:"Zulip channel ID"`
	Name         string `json:"name" metadata:"name" description:"Channel name, as used in tool calls with a #"`
	Organization string `json:"organization" metadata:"organization" description:"Name of the organization the channel is in"`
	Private      bool   `json:"private" metadata:"private" description:"Whether the channel is private, so only its subscribers can see it"`
	WebPublic    bool   `json:"web_public" metadata:"web_public" description:"Whether anyone on the internet can read the channel without signing in"`
	Archived     bool   `json:"archived" metadata:"archived" description:"Whether the channel is archived"`
	Description  string `json:"description" metadata:"description" description:"Channel description, on one line and cut to 500 bytes"`
	CreatedBy    string `json:"created_by" metadata:"created_by" description:"Display name of the person who created the channel"`
	CreatedAt    string `json:"created_at" metadata:"created_at" description:"When the channel was created"`
	URL          string `json:"url" metadata:"url" description:"Channel URL in Zulip"`
}
