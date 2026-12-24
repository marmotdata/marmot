// Package chatops keeps what Marmot's chat bots need remembered: the bots it is connected to, the chat accounts people linked, the channels teams chose, and which replica listens.
//
// Marmot is often reachable only on a private network, so everything here is outbound: it calls the platforms' web APIs, and hears messages and button presses over a connection it opens itself. No public address is ever needed.
//
// A chat account counts as a Marmot user only after that user made a one-time code in Marmot and sent it from the account, which the platform vouches for. It is never matched by its name.
package chatops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Events a destination can hear.
const (
	// EventProposal is an agent's change waiting for approval.
	EventProposal = "task_proposal"
	// EventRunFailed is an agent's run that failed or did not complete.
	EventRunFailed = "task_run_failed"
	// EventResult is an agent's run that handed in a result.
	EventResult = "task_result"
)

// Events lists the events, in the order the UI shows them.
var Events = []string{EventProposal, EventRunFailed, EventResult}

var (
	// ErrNotFound is returned for a connection, destination or link that does not exist, or that whoever asks may not know of.
	ErrNotFound = errors.New("not found")
	// ErrExists is returned when a team already has the channel.
	ErrExists = errors.New("this team already uses that channel")
	// ErrAnswersElsewhere is returned when another team's channel setting already has Marmot answer there.
	ErrAnswersElsewhere = errors.New("that channel already has answers for another team, and a channel answers for one team")
	// ErrDisabled is returned when the configuration switches chat off.
	ErrDisabled = errors.New("chat is switched off in Marmot's configuration (chat.enabled)")
	// ErrConnection is returned when a connection is missing or has no working credentials.
	ErrConnection = errors.New("that chat bot cannot be used: check it in Settings, Chat")
	// ErrConnected is returned for connecting a workspace that has a connection.
	ErrConnected = errors.New("that workspace is already connected: change the token of its connection instead")
	// ErrReadOnly is returned for a change to a bot Marmot's configuration sets.
	ErrReadOnly = errors.New("this chat bot comes from Marmot's configuration and cannot be changed here")
	// ErrNoEncryption is returned when the server has no key to store a token with.
	ErrNoEncryption = errors.New("a chat token can only be stored once server.encryption_key is set")
	// ErrForbidden is returned when someone may not do what they asked.
	ErrForbidden = errors.New("you may not change this team's channels")
	// ErrResultsForbidden is returned when someone who may not read agents' results asks for results to be posted.
	ErrResultsForbidden = errors.New("posting results needs permission to read them")
	// ErrExternal is returned for a channel shared with another company, until whoever manages the team confirms that it may be used.
	ErrExternal = errors.New("people outside your company can read this channel. Confirm that before Marmot posts or answers there")
	// ErrNotLinked is returned for a chat account no active Marmot user may use chat from.
	ErrNotLinked = errors.New("this chat account is not linked to a Marmot user")
	// ErrLinkedApart is an ErrNotLinked for an account that writes directly to a bot of several workspaces and is linked to a different user in each. None of them is ever picked.
	ErrLinkedApart = fmt.Errorf("%w alone: it is linked to different users in different places, so unlink it and link it again", ErrNotLinked)
	// ErrMayNotChat is an ErrNotLinked for an account whose user was switched off or may not use chat.
	ErrMayNotChat = fmt.Errorf("%w that may use chat", ErrNotLinked)
	// errLinkedElsewhere is returned for a chat account that is someone else's. Only the account itself, its user or an administrator ends that link.
	errLinkedElsewhere = errors.New("this chat account is linked to another Marmot user")
)

// ValidationError is a problem with input the caller can fix.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

func invalid(field, message string) error { return &ValidationError{Field: field, Message: message} }

// VerifyError is why a platform did not confirm a bot's tokens. Its text never holds them.
type VerifyError struct {
	Provider string
	// Refused is set when the platform turned the tokens down, rather than was out of reach.
	Refused bool
	// Missing says in words what stops the bot from working, when that is why.
	Missing []string
	err     error
}

func (e *VerifyError) Error() string {
	if e.Refused {
		return title(e.Provider) + " refused the token: " + e.err.Error()
	}
	if len(e.Missing) > 0 {
		return "the bot is not ready: " + e.err.Error()
	}
	return title(e.Provider) + " did not confirm the token: " + e.err.Error()
}

func (e *VerifyError) Unwrap() error { return e.err }

// Editor is who changes something, for the record.
type Editor struct {
	UserID string
	Name   string
}

// Connection is a bot as the API shows it: everything but its tokens.
type Connection struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	Name          string `json:"name"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	BotUserID     string `json:"bot_user_id"`
	BotName       string `json:"bot_name"`
	// BotURL opens a conversation with the bot, or the page that installs it, where the platform has one.
	BotURL      string `json:"bot_url,omitempty"`
	HasAppToken bool   `json:"has_app_token"`
	LinkBase    string `json:"link_base"`
	Enabled     bool   `json:"enabled"`
	// ReadOnly is set on a bot Marmot's configuration sets.
	ReadOnly bool `json:"read_only"`
	// GoneFromConfig is set on a bot the configuration used to set and no longer does. It does nothing until it is given a token here or removed.
	GoneFromConfig bool `json:"gone_from_config,omitempty"`
	// OK is whether it has tokens and they worked when last used.
	OK        bool       `json:"ok"`
	LastOKAt  *time.Time `json:"last_ok_at,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	CreatedBy string     `json:"created_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
} // @name ChatConnection

// BotCheck is what a platform says about a token before it is saved.
type BotCheck struct {
	Name          string `json:"name"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	URL           string `json:"url,omitempty"`
	// Ready is whether the bot can be saved as it is. Missing says in words what is not, and Notes what works differently because of how it is set up.
	Ready   bool     `json:"ready"`
	Missing []string `json:"missing"`
	Notes   []string `json:"notes"`
} // @name ChatBotCheck

// ConnectionInput connects a bot or changes one. On a change, a token left out keeps the stored one.
type ConnectionInput struct {
	Provider string  `json:"provider"`
	Name     string  `json:"name"`
	BotToken *string `json:"bot_token,omitempty"`
	AppToken *string `json:"app_token,omitempty"`
	// LinkBase is Marmot's address as the browser sees it, for links in messages when server.root_url is not set.
	LinkBase string `json:"link_base"`
	Enabled  *bool  `json:"enabled,omitempty"`
} // @name ChatConnectionInput

// String keeps the tokens out of anything printed.
func (in ConnectionInput) String() string { return "chat connection to " + in.Provider }

// GoString does so for %#v.
func (in ConnectionInput) GoString() string { return in.String() }

// Destination is a channel a team chose.
type Destination struct {
	ID           string   `json:"id"`
	TeamID       string   `json:"team_id"`
	Provider     string   `json:"provider"`
	ConnectionID string   `json:"connection_id"`
	ChannelID    string   `json:"channel_id"`
	ChannelName  string   `json:"channel_name"`
	Events       []string `json:"events"`
	// TaskIDs narrows the events to these agents; empty means every agent.
	TaskIDs []string `json:"task_ids"`
	// IncludeResults posts the start of a result, not only that one is ready. Results carry data the agent read.
	IncludeResults bool `json:"include_results"`
	// Answers has Marmot answer questions there, with only what every member of the team may see.
	Answers bool `json:"answers"`
	// External is set for a channel shared with another company, as far as the platform last said. Marmot neither posts nor answers there until ExternalConfirmed.
	External          bool       `json:"external"`
	ExternalConfirmed bool       `json:"external_confirmed"`
	Enabled           bool       `json:"enabled"`
	LastSentAt        *time.Time `json:"last_sent_at,omitempty"`
	LastError         *string    `json:"last_error,omitempty"`
	CreatedBy         string     `json:"created_by"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`

	// ownerID is the user who last saved it, whose access every post is checked against.
	ownerID string
} // @name ChatDestination

// DestinationInput is a destination as a caller writes it. Its connection is fixed once it is made.
type DestinationInput struct {
	ConnectionID   string   `json:"connection_id"`
	ChannelID      string   `json:"channel_id"`
	Events         []string `json:"events"`
	TaskIDs        []string `json:"task_ids"`
	IncludeResults bool     `json:"include_results"`
	Answers        bool     `json:"answers"`
	Enabled        *bool    `json:"enabled"`
	// ExternalConfirmed says that people outside the company may read what Marmot says there. It counts only for a channel that is shared with them, and left out it stays as it is.
	ExternalConfirmed *bool `json:"external_confirmed,omitempty"`
} // @name ChatDestinationInput

// Link is a chat account linked to a Marmot user.
type Link struct {
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	Provider       string    `json:"provider"`
	WorkspaceID    string    `json:"workspace_id"`
	WorkspaceName  string    `json:"workspace_name"`
	ExternalUserID string    `json:"external_user_id"`
	ExternalName   string    `json:"external_name"`
	CreatedAt      time.Time `json:"created_at"`
} // @name ChatAccountLink

// LinkedUser is a link as an administrator sees it.
type LinkedUser struct {
	Link
	Username string `json:"username"`
	UserName string `json:"user_name"`
} // @name ChatLinkedUser

// LinkCode is a code to send from a chat account, shown once.
type LinkCode struct {
	Provider string `json:"provider"`
	Code     string `json:"code"`
	// Command is what to send, on a platform where it is typed.
	Command string `json:"command"`
	// URLs open a bot's chat with the code filled in, one for each bot, on a platform that can.
	URLs      []LinkURL `json:"urls,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
} // @name ChatLinkCode

// LinkURL opens one bot's chat.
type LinkURL struct {
	Name string `json:"name"`
	URL  string `json:"url"`
} // @name ChatLinkURL

// String keeps a live code out of anything printed.
func (c LinkCode) String() string { return "link code for " + c.Provider }

// GoString does so for %#v.
func (c LinkCode) GoString() string { return c.String() }

// PlatformStatus is one platform as everyone may see it.
type PlatformStatus struct {
	Provider string `json:"provider"`
	// Connected is whether a working bot is connected, and Listening whether some replica hears it now.
	Connected bool `json:"connected"`
	Listening bool `json:"listening"`
} // @name ChatPlatformStatus

// Status says what chat can do here.
type Status struct {
	Enabled   bool             `json:"enabled"`
	Platforms []PlatformStatus `json:"platforms"`
} // @name ChatStatus

// WorkspaceView is a connected workspace, as someone choosing a channel sees it.
type WorkspaceView struct {
	ConnectionID string `json:"connection_id"`
	Provider     string `json:"provider"`
	Name         string `json:"name"`
	OK           bool   `json:"ok"`
	Listening    bool   `json:"listening"`
} // @name ChatWorkspace

// ConnectionSource is what Service needs from whatever keeps the bots. Connections is one, and an instance may keep them elsewhere. A source may also have the methods of linkBaser, healthRecorder and cursors.
type ConnectionSource interface {
	// ChatWorkspaces lists the provider's connections.
	ChatWorkspaces(ctx context.Context, provider string) ([]chat.Workspace, error)
	// ChatCredentials returns one connection's credentials. It returns an error wrapping ErrConnection when there is no such connection or it has none.
	ChatCredentials(ctx context.Context, connectionID string) (*chat.Credentials, error)
}

type linkBaser interface {
	ChatLinkBase(ctx context.Context, connectionID string) (string, error)
}

type healthRecorder interface {
	ChatHealth(ctx context.Context, creds *chat.Credentials, err error)
}

type cursors interface {
	ChatCursor(creds *chat.Credentials) chat.Cursor
}

type syncer interface {
	// Recognise has the configuration's bots that the database knows usable, with no platform asked.
	Recognise(ctx context.Context) error
	Sync(ctx context.Context) error
}

type watcher interface {
	// Watch calls changed whenever somebody changes a bot, on any replica, and once at first for what it may have missed. It returns when ctx ends or it can no longer tell.
	Watch(ctx context.Context, changed func()) error
}

// Users looks up Marmot users.
type Users interface {
	Get(ctx context.Context, id string) (*user.User, error)
}

// Teams looks up who is in a team. It is team.Service.
type Teams interface {
	GetMember(ctx context.Context, teamID, userID string) (*team.TeamMember, error)
}

// Access says what a user may do now. The default reads the user's own roles; a build with finer access sets its own.
type Access interface {
	Principal(ctx context.Context, u *user.User) (auth.Principal, error)
}

// FlatAccess is Access over Marmot's roles.
type FlatAccess struct{}

// Principal implements Access.
func (FlatAccess) Principal(_ context.Context, u *user.User) (auth.Principal, error) {
	return auth.NewUserPrincipal(u), nil
}
