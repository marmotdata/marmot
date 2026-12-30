package v1

import (
	"context"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/pkg/config"
)

// fakeModelEnv connects a stand-in model that answers in a fixed way, for working on Marmot without a real one. It is for development only and is left out of the configuration reference on purpose.
const fakeModelEnv = "MARMOT_DEV_FAKE_MODEL"

// newAssistant is Marmot, the assistant. It is there whether or not a language model is connected and says when there is none, so connecting one needs no restart. Its calls go through the server's own routes, which RegisterRoutes gives it. It starts removing old conversations at once.
func newAssistant(cfg *config.Config, db *pgxpool.Pool, models *modelconn.Service, st settings.Store, users user.Service, tokens auth.Service) *assistant.Service {
	if os.Getenv(fakeModelEnv) == "true" {
		connectFakeModel(models)
	}
	svc := assistant.New(db, models, assistant.Config{BaseURL: cfg.Server.RootURL}).WithSettings(st).WithRefusals(models.Refused).WithReadBack(func(ctx context.Context, userID string) (string, error) {
		u, err := users.Get(ctx, userID)
		if err != nil {
			return "", err
		}
		return tokens.GenerateChatToken(ctx, u, "", time.Minute)
	})
	if m, err := install.CoreManifest(); err != nil {
		log.Warn().Err(err).Msg("Marmot, the assistant, cannot prepare connections")
	} else {
		names, connects := make(map[string]string, len(m.Plugins)), make(map[string]install.Connects, len(m.Plugins))
		for id, pin := range m.Plugins {
			names[id] = id
			if pin.Summary != nil && pin.Summary.Name != "" {
				names[id] = pin.Summary.Name
			}
			if pin.Connects != nil {
				connects[id] = *pin.Connects
			}
		}
		svc.WithSources(assistant.Sources{Names: names, Declarations: m.Declarations(), Connects: connects})
	}
	svc.Start(context.Background())
	return svc
}

func connectFakeModel(models *modelconn.Service) {
	fake := assistant.NewFakeModel()
	err := models.AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "dev-stand-in", Name: "Stand-in for development", Model: fake.Name(), ContextTokens: 200_000, ReadOnly: true, Location: modelconn.LocationLocal},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return fake, nil },
	})
	if err != nil {
		log.Error().Err(err).Msg("The stand-in model could not be connected")
		return
	}
	log.Warn().Msg("A stand-in model for development is connected because " + fakeModelEnv + " is set: never set it on a Marmot people use")
}
