package slack

// WorkspaceFields represents Slack workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	TeamID string `json:"team_id" metadata:"team_id" description:"Slack workspace (team) ID"`
	URL    string `json:"url" metadata:"url" description:"Workspace URL"`
}

// ChannelFields represents Slack channel metadata fields
// +marmot:metadata
type ChannelFields struct {
	ChannelID   string `json:"channel_id" metadata:"channel_id" description:"Slack channel ID"`
	Workspace   string `json:"workspace" metadata:"workspace" description:"Name of the workspace the channel is in"`
	Topic       string `json:"topic" metadata:"topic" description:"Channel topic"`
	Purpose     string `json:"purpose" metadata:"purpose" description:"Channel purpose"`
	Private     bool   `json:"private" metadata:"private" description:"Whether the channel is private"`
	Archived    bool   `json:"archived" metadata:"archived" description:"Whether the channel is archived"`
	General     bool   `json:"general" metadata:"general" description:"Whether this is the workspace's general channel"`
	Shared      bool   `json:"shared" metadata:"shared" description:"Whether the channel is shared with another organisation"`
	MemberCount int    `json:"member_count" metadata:"member_count" description:"Number of members"`
	CreatedAt   string `json:"created_at" metadata:"created_at" description:"When the channel was created"`
	URL         string `json:"url" metadata:"url" description:"Channel URL in Slack"`
}
