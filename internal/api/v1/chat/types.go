package chat

import (
	"time"

	platform "github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// Platform is a chat platform a bot can be connected on.
type Platform struct {
	Provider string `json:"provider"`
	// AppManifest describes the app to create at the platform, as JSON, where the platform takes one.
	AppManifest string `json:"app_manifest,omitempty"`
	// CreateURL opens the platform's own page for creating the app, with the manifest filled in.
	CreateURL string `json:"create_url,omitempty"`
} // @name ChatPlatform

// Platforms is every platform this server speaks.
type Platforms struct {
	Platforms []Platform `json:"platforms"`
} // @name ChatPlatforms

// States of a connection.
const (
	StateListening  = "listening"
	StateConnecting = "connecting"
	StateFailed     = "failed"
)

// Connection is one bot on one platform, without its tokens.
type Connection struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	// Name is what the connection is called in Marmot.
	Name    string `json:"name"`
	BotName string `json:"bot_name"`
	// BotURL opens a conversation with the bot, where the platform has such an address.
	BotURL string `json:"bot_url,omitempty"`
	// WorkspaceName is the Slack workspace or Discord server the bot is in, empty where the platform has none.
	WorkspaceName string `json:"workspace_name"`
	// Provided is set on a bot the server's configuration sets, which cannot be changed here.
	Provided bool `json:"provided"`
	// State is listening while the bot hears people, connecting until it first does, and failed when it cannot, with last_error saying why.
	State     string `json:"state" enums:"listening,connecting,failed"`
	LastError string `json:"last_error,omitempty"`
	// LinkBase is where links in the bot's messages lead, empty when Marmot does not know its own address.
	LinkBase  string     `json:"link_base"`
	LastOKAt  *time.Time `json:"last_ok_at,omitempty"`
	CreatedBy string     `json:"created_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
} // @name ChatConnection

// Connections is every bot, and whether another can be connected.
type Connections struct {
	Connections []Connection `json:"connections"`
	// Enabled is false when chat is switched off in the server's configuration.
	Enabled bool `json:"enabled"`
	// NeedsEncryptionKey is set while the server has no encryption key, without which no token can be stored.
	NeedsEncryptionKey bool `json:"needs_encryption_key"`
} // @name ChatConnections

// ConnectRequest connects a bot.
type ConnectRequest struct {
	Provider string `json:"provider"`
	Name     string `json:"name,omitempty"`
	BotToken string `json:"bot_token"`
	// AppToken is Slack's app-level token, which it needs for Marmot to hear messages.
	AppToken string `json:"app_token,omitempty"`
	// LinkBase is Marmot's address as this browser sees it, for links in messages when server.root_url is not set.
	LinkBase string `json:"link_base,omitempty"`
} // @name ConnectChatRequest

// UpdateRequest changes a bot. What is left out stays as it is.
type UpdateRequest struct {
	Name     *string `json:"name,omitempty"`
	BotToken *string `json:"bot_token,omitempty"`
	AppToken *string `json:"app_token,omitempty"`
	LinkBase *string `json:"link_base,omitempty"`
} // @name UpdateChatConnectionRequest

// VerifyRequest is a bot's tokens to check. ID names a connection they are to replace the tokens of, whose stored ones stand in for those left out.
type VerifyRequest struct {
	Provider string  `json:"provider"`
	BotToken *string `json:"bot_token,omitempty"`
	AppToken *string `json:"app_token,omitempty"`
	ID       string  `json:"id,omitempty"`
} // @name VerifyChatRequest

// String and GoString keep the tokens out of anything printed.
func (ConnectRequest) String() string   { return "[chat tokens]" }
func (ConnectRequest) GoString() string { return "[chat tokens]" }

// String and GoString keep the tokens out of anything printed.
func (UpdateRequest) String() string   { return "[chat tokens]" }
func (UpdateRequest) GoString() string { return "[chat tokens]" }

// String and GoString keep the tokens out of anything printed.
func (VerifyRequest) String() string   { return "[chat tokens]" }
func (VerifyRequest) GoString() string { return "[chat tokens]" }

// Check is what the platform says about tokens.
type Check struct {
	// OK is whether the bot can be connected as it is.
	OK            bool   `json:"ok"`
	BotName       string `json:"bot_name,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	// Problems says what is missing and what to do about it. With ok set, it says what works differently because of how the bot is set up.
	Problems []string `json:"problems"`
	// InviteURL adds the bot to a server, for Discord.
	InviteURL string `json:"invite_url,omitempty"`
} // @name ChatCheck

// Channels are those a bot can post in.
type Channels struct {
	Channels []platform.Channel `json:"channels"`
	// SeenOnly is set where the platform has no list of a bot's channels, so these are the ones Marmot saw it added to.
	SeenOnly bool `json:"seen_only,omitempty"`
} // @name ChatChannels

// TestRequest names the channel a test message goes to. Without one it goes to the chat account the caller linked.
type TestRequest struct {
	ChannelID string `json:"channel_id,omitempty"`
} // @name ChatTestRequest

// Destination is a channel a team chose.
type Destination struct {
	chatops.Destination
	TeamName      string `json:"team_name"`
	WorkspaceName string `json:"workspace_name,omitempty"`
} // @name ChatDestinationDetails

// Destinations is a list of channels.
type Destinations struct {
	Destinations []Destination `json:"destinations"`
} // @name ChatDestinations

// DestinationUpdate changes a channel's settings. What is left out stays as it is.
type DestinationUpdate struct {
	ChannelID      *string   `json:"channel_id,omitempty"`
	Events         *[]string `json:"events,omitempty"`
	TaskIDs        *[]string `json:"task_ids,omitempty"`
	IncludeResults *bool     `json:"include_results,omitempty"`
	Answers        *bool     `json:"answers,omitempty"`
	Enabled        *bool     `json:"enabled,omitempty"`
	// ExternalConfirmed says that people outside the company may read what Marmot says in a channel shared with them.
	ExternalConfirmed *bool `json:"external_confirmed,omitempty"`
} // @name UpdateChatDestinationRequest

// Workspaces are the bots a team can choose a channel of.
type Workspaces struct {
	Workspaces []chatops.WorkspaceView `json:"workspaces"`
} // @name ChatWorkspaces

// Links are the caller's own linked chat accounts.
type Links struct {
	Links []*chatops.Link `json:"links"`
} // @name ChatLinks

// LinkedUsers are the accounts linked in a bot's workspace.
type LinkedUsers struct {
	Links []chatops.LinkedUser `json:"links"`
} // @name ChatLinkedUsers

// LinkCodeRequest asks for a code to link an account on a platform with.
type LinkCodeRequest struct {
	Provider string `json:"provider"`
} // @name ChatLinkCodeRequest

// Settings are the choices that hold for every bot.
type Settings struct {
	// ApproveFromChat is whether people may approve a change from the direct message they get about it.
	ApproveFromChat bool `json:"approve_from_chat"`
	// ApproveFromChatFromConfig is set when the server's configuration makes that choice, so it cannot be changed here.
	ApproveFromChatFromConfig bool `json:"approve_from_chat_from_config,omitempty"`
} // @name ChatSettings

// SettingsRequest changes those choices.
type SettingsRequest struct {
	ApproveFromChat *bool `json:"approve_from_chat"`
} // @name UpdateChatSettingsRequest
