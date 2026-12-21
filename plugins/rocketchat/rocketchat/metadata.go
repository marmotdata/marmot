package rocketchat

// WorkspaceFields represents Rocket.Chat workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	Name    string `json:"name" metadata:"name" description:"Workspace site name"`
	Host    string `json:"host" metadata:"host" description:"Host name of the workspace's address"`
	URL     string `json:"url" metadata:"url" description:"Workspace URL"`
	Version string `json:"version" metadata:"version" description:"Rocket.Chat version the workspace runs, as major.minor"`
}

// TeamFields represents Rocket.Chat team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID      string `json:"team_id" metadata:"team_id" description:"Rocket.Chat team ID"`
	Name        string `json:"name" metadata:"name" description:"Team name, which is also the name of its main room"`
	Private     bool   `json:"private" metadata:"private" description:"Whether the team is private, so only its members can see it"`
	Topic       string `json:"topic" metadata:"topic" description:"Topic of the team's main room, on one line and cut to 500 bytes"`
	Description string `json:"description" metadata:"description" description:"Description of the team's main room, on one line and cut to 500 bytes"`
	CreatedBy   string `json:"created_by" metadata:"created_by" description:"Display name of the person who created the team"`
	CreatedAt   string `json:"created_at" metadata:"created_at" description:"When the team was created"`
	URL         string `json:"url" metadata:"url" description:"Team URL in Rocket.Chat"`
}

// ChannelFields represents Rocket.Chat channel metadata fields
// +marmot:metadata
type ChannelFields struct {
	ChannelID   string `json:"channel_id" metadata:"channel_id" description:"Rocket.Chat room ID"`
	Name        string `json:"name" metadata:"name" description:"Channel name, as used in its URL and in tool calls with a #"`
	Team        string `json:"team" metadata:"team" description:"Name of the team the channel belongs to, if any"`
	Private     bool   `json:"private" metadata:"private" description:"Whether the channel is a private group, so only its members can see it"`
	ReadOnly    bool   `json:"read_only" metadata:"read_only" description:"Whether only people allowed to post in read-only rooms can post in the channel"`
	Archived    bool   `json:"archived" metadata:"archived" description:"Whether the channel is archived"`
	Topic       string `json:"topic" metadata:"topic" description:"Channel topic, on one line and cut to 500 bytes"`
	Description string `json:"description" metadata:"description" description:"Channel description, on one line and cut to 500 bytes"`
	CreatedBy   string `json:"created_by" metadata:"created_by" description:"Display name of the person who created the channel"`
	CreatedAt   string `json:"created_at" metadata:"created_at" description:"When the channel was created"`
	URL         string `json:"url" metadata:"url" description:"Channel URL in Rocket.Chat"`
}
