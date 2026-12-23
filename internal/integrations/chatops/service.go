package chatops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Config is what the service needs to know of the instance.
type Config struct {
	// RootURL is server.root_url, Marmot's address as people's browsers reach it, for the links in messages. It may be a private address, or empty.
	RootURL string
	// Disabled switches posting and listening off.
	Disabled bool
	// ApproveFromChat is chat.approve_from_chat, nil when the configuration leaves it to the console.
	ApproveFromChat *bool
	// CodeKey keys the hashes of link codes. It is empty without an encryption key, and then they are only hashed.
	CodeKey []byte
}

// Deps are what the service is built on.
type Deps struct {
	DB        *pgxpool.Pool
	Conns     ConnectionSource
	Platforms []chat.Platform
	Users     Users
	Teams     Teams
	// Access is FlatAccess when it is nil.
	Access   Access
	Settings settings.Store
	// Agents and Changes are what channels are told of. Without both, nothing is posted by itself.
	Agents  Agents
	Changes Changes
	// Audience says what everyone who reads a channel may do. Without it, a channel is told only that there is something to open in Marmot.
	Audience auth.AudienceResolver
	// Notify tells a user something in Marmot. Without it, nobody is told there that an account was linked to theirs.
	Notify func(ctx context.Context, userID, title, message string) error
}

// Conversation takes what people say to a bot and the buttons they press. It is set with SetConversation; until then a bot only links accounts. Each method is chat.Handler's own, for the connection it came in on. It hears each event once, and only from a workspace somebody connected.
type Conversation interface {
	// Allow reports whether an account may send or press anything more just now. It is asked before anything of an event is recorded. channelID is empty for a direct message.
	Allow(connectionID string, from chat.Actor, channelID string) bool
	// NotConnected answers a mention in a workspace nobody connected, through a connection of the same bot. The event was not recorded.
	NotConnected(connectionID string, in chat.Inbound)
	// TooFast answers a message Allow held back.
	TooFast(connectionID string, in chat.Inbound)
	Message(ctx context.Context, connectionID string, in chat.Inbound) error
	// Command takes every command but link and unlink.
	Command(ctx context.Context, connectionID string, cmd chat.Command) chat.Outgoing
	Press(ctx context.Context, connectionID string, p chat.Press) chat.PressResult
	// TookOver is called when this replica starts to listen, so that it can close what the one before it left open. Listening waits for it to return.
	TookOver(ctx context.Context)
}

// Service is chat on this instance.
type Service struct {
	cfg       Config
	store     *store
	conns     ConnectionSource
	platforms platforms
	users     Users
	teams     Teams
	access    Access
	settings  settings.Store
	agents    Agents
	changes   Changes
	audience  auth.AudienceResolver
	talk      Conversation
	notify    func(ctx context.Context, userID, title, message string) error
	now       func() time.Time
	// telling is what is still being said about links.
	telling sync.WaitGroup
	// externals are the channels other companies read.
	externals externals

	lease    *lease
	listener *supervisor
}

// NewService returns the service. Call Start to listen.
func NewService(cfg Config, deps Deps) *Service {
	s := &Service{
		cfg: cfg, store: &store{db: deps.DB, codeKey: cfg.CodeKey}, conns: deps.Conns, platforms: newPlatforms(deps.Platforms),
		users: deps.Users, teams: deps.Teams, access: deps.Access, settings: deps.Settings, now: time.Now,
		agents: deps.Agents, changes: deps.Changes, audience: deps.Audience, notify: deps.Notify,
		lease: newLease(deps.DB), externals: externals{known: map[string]externalSaid{}},
	}
	if s.access == nil {
		s.access = FlatAccess{}
	}
	s.listener = newSupervisor(s)
	return s
}

// SetConversation gives the bots something to say. Call it before Start.
func (s *Service) SetConversation(c Conversation) { s.talk = c }

// Enabled reports whether chat is on here.
func (s *Service) Enabled() bool {
	return s != nil && !s.cfg.Disabled && s.conns != nil && len(s.platforms) > 0
}

// Start begins listening on whichever replica holds the lease.
func (s *Service) Start(ctx context.Context) {
	if s.Enabled() {
		s.listener.start(ctx)
	}
}

// Stop closes the connections and lets another replica take over at once.
func (s *Service) Stop() {
	if s != nil {
		s.listener.stop()
		s.telling.Wait()
	}
}

// Status says which platforms are connected and heard, on any replica.
func (s *Service) Status(ctx context.Context) (Status, error) {
	out := Status{Enabled: s.Enabled(), Platforms: []PlatformStatus{}}
	if s == nil {
		return out, nil
	}
	views, err := s.Workspaces(ctx)
	if err != nil {
		return Status{}, err
	}
	for _, provider := range s.platforms.providers() {
		p := PlatformStatus{Provider: provider}
		for _, v := range views {
			if v.Provider == provider {
				p.Connected = p.Connected || v.OK
				p.Listening = p.Listening || v.Listening
			}
		}
		out.Platforms = append(out.Platforms, p)
	}
	return out, nil
}

// Workspaces lists the connections a channel can be chosen from.
func (s *Service) Workspaces(ctx context.Context) ([]WorkspaceView, error) {
	out := []WorkspaceView{}
	if !s.Enabled() {
		return out, nil
	}
	listening, err := s.lease.listening(ctx)
	if err != nil {
		return nil, err
	}
	for _, provider := range s.platforms.providers() {
		ws, err := s.conns.ChatWorkspaces(ctx, provider)
		if err != nil {
			return nil, fmt.Errorf("listing %s connections: %w", provider, err)
		}
		for _, w := range ws {
			out = append(out, WorkspaceView{ConnectionID: w.ConnectionID, Provider: provider, Name: w.Name, OK: w.OK, Listening: slices.Contains(listening, w.ConnectionID)})
		}
	}
	return out, nil
}

// Credentials returns a working connection's credentials and its adapter, to make one call with.
func (s *Service) Credentials(ctx context.Context, connectionID string) (*chat.Credentials, chat.Platform, error) {
	if !s.Enabled() {
		return nil, nil, ErrDisabled
	}
	creds, err := s.conns.ChatCredentials(ctx, connectionID)
	if errors.Is(err, ErrConnection) {
		return nil, nil, ErrConnection
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading a chat connection: %w", err)
	}
	p, ok := s.platforms[creds.Provider]
	if !ok || !creds.OK || creds.BotToken == "" {
		return nil, nil, ErrConnection
	}
	return creds, p, nil
}

// Clean takes a connection's tokens out of an error from its platform. Use it on every such error before it is logged, kept or shown.
func Clean(creds *chat.Credentials, err error) error {
	if creds == nil {
		return err
	}
	return tokens{bot: creds.BotToken, app: creds.AppToken}.clean(err)
}

// Channels lists the channels a connection's bot can post to.
func (s *Service) Channels(ctx context.Context, connectionID string) ([]chat.Channel, error) {
	creds, p, err := s.Credentials(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	return s.channels(ctx, p, creds)
}

// channels asks the platform, or where it has no such list reads the channels the bot was seen to be added to.
func (s *Service) channels(ctx context.Context, p chat.Platform, creds *chat.Credentials) ([]chat.Channel, error) {
	out, err := p.Channels(ctx, creds)
	if errors.Is(err, chat.ErrNoChannelList) {
		return s.store.knownChannels(ctx, creds.ConnectionID)
	}
	if err != nil {
		return nil, fmt.Errorf("listing channels: %w", Clean(creds, err))
	}
	return out, nil
}

// URL is the address of a page of Marmot for a message on connectionID, or empty when there is no address to give.
func (s *Service) URL(ctx context.Context, connectionID, path string) string {
	base := s.cfg.RootURL
	if base == "" {
		if l, ok := s.conns.(linkBaser); ok {
			var err error
			if base, err = l.ChatLinkBase(ctx, connectionID); err != nil {
				log.Warn().Err(err).Str("connection_id", connectionID).Msg("Reading the address for links in chat failed")
			}
		}
	}
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + path
}
