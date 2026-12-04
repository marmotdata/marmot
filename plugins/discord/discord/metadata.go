package discord

// ServerFields represents Discord server metadata fields
// +marmot:metadata
type ServerFields struct {
	GuildID     string `json:"guild_id" metadata:"guild_id" description:"Discord server ID"`
	MemberCount int    `json:"member_count" metadata:"member_count" description:"Approximate number of members"`
	Locale      string `json:"locale" metadata:"locale" description:"The server's preferred locale"`
	URL         string `json:"url" metadata:"url" description:"Server URL in Discord"`
}

// ChannelFields represents Discord channel metadata fields
// +marmot:metadata
type ChannelFields struct {
	ChannelID   string `json:"channel_id" metadata:"channel_id" description:"Discord channel ID"`
	Server      string `json:"server" metadata:"server" description:"Name of the server the channel is in"`
	ChannelType string `json:"channel_type" metadata:"channel_type" description:"Kind of channel: text, announcement, forum or media"`
	Category    string `json:"category" metadata:"category" description:"Category the channel is listed under"`
	Topic       string `json:"topic" metadata:"topic" description:"Channel topic"`
	Private     bool   `json:"private" metadata:"private" description:"Whether the channel is hidden from @everyone"`
	NSFW        bool   `json:"nsfw" metadata:"nsfw" description:"Whether the channel is age-restricted"`
	URL         string `json:"url" metadata:"url" description:"Channel URL in Discord"`
}
