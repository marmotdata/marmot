package mattermost

// TeamFields represents Mattermost team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID    string `json:"team_id" metadata:"team_id" description:"Mattermost team ID"`
	Name      string `json:"name" metadata:"name" description:"Team name, as used in its URL"`
	Open      bool   `json:"open" metadata:"open" description:"Whether anyone on the server may join the team without an invitation"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the team was created"`
	URL       string `json:"url" metadata:"url" description:"Team URL in Mattermost"`
}

// ChannelFields represents Mattermost channel metadata fields
// +marmot:metadata
type ChannelFields struct {
	ChannelID string `json:"channel_id" metadata:"channel_id" description:"Mattermost channel ID"`
	Name      string `json:"name" metadata:"name" description:"Channel name, as used in its URL and in tool calls with a #"`
	Team      string `json:"team" metadata:"team" description:"Name of the team the channel is in"`
	Private   bool   `json:"private" metadata:"private" description:"Whether the channel is private"`
	Archived  bool   `json:"archived" metadata:"archived" description:"Whether the channel is archived"`
	Purpose   string `json:"purpose" metadata:"purpose" description:"Channel purpose"`
	Header    string `json:"header" metadata:"header" description:"Channel header, on one line and cut to 500 bytes"`
	CreatedBy string `json:"created_by" metadata:"created_by" description:"Display name of the person who created the channel"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the channel was created"`
	URL       string `json:"url" metadata:"url" description:"Channel URL in Mattermost"`
}
