package v1

import (
	"github.com/jackc/pgx/v5/pgxpool"

	chatAPI "github.com/marmotdata/marmot/internal/api/v1/chat"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/pkg/config"
)

// ChatPlatforms are the chat platforms this server speaks. A new one is added here, and to chatPlatformViews when it takes an app manifest.
func ChatPlatforms() []chat.Platform {
	return []chat.Platform{slack.New()}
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

// chatSetup is chat on this server.
type chatSetup struct {
	service     *chatops.Service
	connections *chatops.Connections
	platforms   []chat.Platform
}

// newChat puts chat together. encryptor is nil without an encryption key, and then only the configuration can set up a bot.
func newChat(cfg *config.Config, db *pgxpool.Pool, encryptor *crypto.Encryptor, st settings.Store, users chatops.Users, teams chatops.Teams, platforms []chat.Platform) *chatSetup {
	connections := chatops.NewConnections(db, encryptor, platforms...)
	return &chatSetup{
		connections: connections, platforms: platforms,
		service: chatops.NewService(
			chatops.Config{RootURL: cfg.Server.RootURL, Disabled: !cfg.Chat.Enabled, ApproveFromChat: cfg.Chat.ApproveFromChat},
			chatops.Deps{DB: db, Conns: connections, Platforms: platforms, Users: users, Teams: teams, Settings: st},
		),
	}
}
