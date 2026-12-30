package v1

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	chatAPI "github.com/marmotdata/marmot/internal/api/v1/chat"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/integrations/chatops/converse"
	"github.com/marmotdata/marmot/internal/integrations/discord"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/integrations/telegram"
	"github.com/marmotdata/marmot/pkg/config"
)

// finishChat is how long answers under way in chat may take to say that they were interrupted when the server stops.
const finishChat = 5 * time.Second

// ChatPlatforms are the chat platforms this server speaks. A new one is added here, and to chatPlatformViews when it takes an app manifest.
func ChatPlatforms() []chat.Platform {
	return []chat.Platform{discord.New(), slack.New(), telegram.New()}
}

// chatPlatformViews are the platforms as the settings page lists them.
func chatPlatformViews(platforms []chat.Platform) []chatAPI.Platform {
	out := []chatAPI.Platform{}
	for _, p := range platforms {
		v := chatAPI.Platform{Provider: p.Provider()}
		if v.Provider == chat.ProviderSlack {
			v.AppManifest, v.CreateURL = slack.Manifest(), slack.CreateURL()
		}
		out = append(out, v)
	}
	return out
}

// chatGate says whether this instance lets people approve changes from chat. What asks is made before the bots are, so they are given later, and until then nobody may.
type chatGate struct {
	bots atomic.Pointer[chatops.Service]
}

func (g *chatGate) mayApprove(ctx context.Context) (bool, error) {
	bots := g.bots.Load()
	if !bots.Enabled() {
		return false, nil
	}
	s, err := bots.Settings(ctx)
	return s.ApproveFromChat, err
}

// chatDeps are what chat is joined to.
type chatDeps struct {
	DB *pgxpool.Pool
	// Encryptor is nil without an encryption key, and then only the configuration can set up a bot.
	Encryptor *crypto.Encryptor
	Settings  settings.Store
	Users     user.Service
	Teams     chatops.Teams
	// Inbox tells people in Marmot what happens to their chat accounts.
	Inbox     *notification.Service
	Tokens    auth.Service
	Audience  auth.AudienceResolver
	Assistant *assistant.Service
	Changes   *actions.Service
	// Agents is nil where the configuration switches agents off, and then channels are told of nothing by themselves.
	Agents    *tasks.Service
	Platforms []chat.Platform
}

// chatSetup is chat on this server: the bots, what listens to them once StartChat is called and what answers.
type chatSetup struct {
	service     *chatops.Service
	connections *chatops.Connections
	platforms   []chat.Platform
	talk        *converse.Service
}

// newChat puts chat together. announcer and gate are what the changes in deps already tell people and ask through, and work from here on.
func newChat(cfg *config.Config, deps chatDeps, announcer *converse.Announcer, gate *chatGate) *chatSetup {
	connections := chatops.NewConnections(deps.DB, deps.Encryptor, deps.Platforms...)
	connections.WatchOn(cfg.BuildDirectDSN())
	bots := chatops.Deps{
		DB: deps.DB, Conns: connections, Platforms: deps.Platforms, Users: deps.Users, Teams: deps.Teams, Settings: deps.Settings,
		Changes: deps.Changes, Audience: deps.Audience, Notify: notifyOf(deps.Inbox),
	}
	if deps.Agents != nil {
		bots.Agents = deps.Agents
	}
	service := chatops.NewService(chatops.Config{RootURL: cfg.Server.RootURL, Disabled: !cfg.Chat.Enabled, ApproveFromChat: cfg.Chat.ApproveFromChat, CodeKey: linkCodeKey(deps.Encryptor)}, bots)
	talk := converse.New(converse.Deps{
		DB: deps.DB, Bots: service, Assistant: deps.Assistant, Tokens: deps.Tokens, Audience: deps.Audience, Actions: deps.Changes, Users: deps.Users, Claim: service.Claim,
		Authenticate: func(ctx context.Context, token string) (auth.Principal, auth.Credential, int) {
			return common.AuthenticateChatToken(ctx, deps.Users, deps.Tokens, cfg, token)
		},
	})
	service.SetConversation(talk)
	announcer.Use(talk)
	gate.bots.Store(service)
	return &chatSetup{service: service, connections: connections, platforms: deps.Platforms, talk: talk}
}

// stop closes the connections to the platforms, and then ends the answers under way.
func (c *chatSetup) stop() {
	c.service.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), finishChat)
	defer cancel()
	c.talk.Close(ctx)
}

// StartChat takes the bots of the configuration and starts listening. A connection to a platform is opened only once a bot is set up there, by one replica at a time.
func (s *Server) StartChat(bots chatops.ConfigBots) {
	s.chat.connections.UseConfig(bots)
	s.assistant.SetChatApprovals(s.chatGate.mayApprove)
	s.chat.service.Start(context.Background())
}

// linkCodeKey is the key link codes are hashed with, or nil without an encryption key.
func linkCodeKey(encryptor *crypto.Encryptor) []byte {
	if encryptor == nil {
		return nil
	}
	key, err := encryptor.DeriveKey("chat link codes")
	if err != nil {
		log.Error().Err(err).Msg("Chat link codes are hashed without a key")
	}
	return key
}

// notifyOf tells one person something in Marmot.
func notifyOf(inbox *notification.Service) func(ctx context.Context, userID, title, message string) error {
	return func(ctx context.Context, userID, title, message string) error {
		_, err := inbox.CreateSync(ctx, notification.CreateNotificationInput{
			Recipients: []notification.Recipient{{Type: notification.RecipientTypeUser, ID: userID}}, Type: notification.TypeSystem, Title: title, Message: message,
			Data: map[string]interface{}{"link": "/account"},
		})
		return err
	}
}
