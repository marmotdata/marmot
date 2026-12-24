package v1

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/updates"
	"github.com/marmotdata/marmot/internal/sample"
	"github.com/marmotdata/marmot/pkg/config"
)

// newSample returns nil where the sample is switched off, which is everywhere but in the quick start.
func newSample(cfg *config.Config, db *pgxpool.Pool, assets asset.Service, pages *docs.Service, terms glossary.Service, entries knowledge.Service, edges lineage.Service, ran runs.Service, pipelines *runs.ScheduleService, teams *team.Service, secrets *crypto.Encryptor, plugins *updates.Manager) *sample.Sample {
	if !cfg.Sample.Enabled {
		return nil
	}
	password, err := crypto.ReadSecretFile(cfg.Sample.PasswordFile)
	if err != nil {
		log.Error().Err(err).Msg("The sample company is switched off, because sample.password_file cannot be read")
		cfg.Sample.Enabled = false
		return nil
	}
	deps := sample.Deps{
		DB: db, Server: sample.Server{Host: cfg.Sample.Host, Port: cfg.Sample.Port, User: cfg.Sample.User, Password: password},
		Assets: assets, Details: assetdetail.NewStore(db), Docs: pages, Glossary: terms, Knowledge: entries, Lineage: edges, Runs: ran, Pipelines: pipelines, Teams: teams,
		Encryptor: secrets, Ready: plugin.GetLoadState().Done(),
	}
	if plugins != nil {
		deps.Plugins = plugins
	}
	return sample.New(deps)
}

// StartSample loads the sample company in the background where it is switched on and has never been loaded.
func (s *Server) StartSample() {
	if s.sample == nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	s.stopSample = stop
	go s.sample.Start(ctx)
}
