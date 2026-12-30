package v1

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	runService "github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/pkg/config"
)

// localRunnerSetup builds the local runner and the hub it connects to. With query.serve.enabled that is the hub runners outside Marmot use too; otherwise one is started when the first tool is switched on and stopped with the last.
type localRunnerSetup struct {
	runner     *localrunner.Runner
	cfg        *config.Config
	db         *pgxpool.Pool
	schedules  *runService.ScheduleService
	encryptor  *crypto.Encryptor
	principals pluginserve.Principals
	// hub and keyring are the shared ones, set before the runner starts, or nil.
	hub     *pluginserve.Hub
	keyring *pluginserve.Keyring
}

func newLocalRunner(cfg *config.Config, db *pgxpool.Pool, schedules *runService.ScheduleService, encryptor *crypto.Encryptor, principals pluginserve.Principals, issuer *workloadidentity.Issuer, connections *githubconnect.Providers) *localRunnerSetup {
	s := &localRunnerSetup{cfg: cfg, db: db, schedules: schedules, encryptor: encryptor, principals: principals}
	replica, err := os.Hostname()
	if err != nil || replica == "" {
		replica = "marmot"
	}
	var minter localrunner.Identity
	if issuer != nil {
		minter = issuer
	}
	s.runner = localrunner.New(localrunner.Options{
		Enabled:            cfg.Plugins.LocalRunner.Enabled,
		Replica:            replica,
		DB:                 db,
		LockDSN:            cfg.BuildDirectDSN(),
		Schedules:          schedules,
		Encryptor:          encryptor,
		Identity:           minter,
		Connections:        connections,
		Open:               s.open,
		OpenOnEveryReplica: s.reachesReplicas(),
		Dir:                filepath.Dir(plugin.CacheDir()),
		AllowedFilePaths:   cfg.Plugins.AllowedFilePaths,
		DeniedFilePaths:    cfg.SecretFiles(),
		Held:               s.held,
	})
	return s
}

// held reads the switch that stops every agent.
func (s *localRunnerSetup) held(ctx context.Context) (held bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT actions_paused FROM task_action_settings WHERE id`).Scan(&held)
	return held, err
}

// owners names the principal each source is served by: whoever claimed it from outside Marmot, else the local runner's account when the pipeline has tools on. A pipeline that only ingests, and one that is gone, has none and is pluginserve.ErrNotConnected.
func (s *localRunnerSetup) owners(ctx context.Context, source string) (pluginserve.Owner, error) {
	schedule, err := s.schedules.GetScheduleByName(ctx, source)
	if errors.Is(err, runService.ErrScheduleNotFound) {
		return pluginserve.Owner{}, fmt.Errorf("%w: %w", pluginserve.ErrNotConnected, err)
	}
	if err != nil {
		return pluginserve.Owner{}, err
	}
	if schedule.Served() {
		return pluginserve.Owner{Type: *schedule.ServedByType, ID: *schedule.ServedByID}, nil
	}
	owner, ok, err := s.runner.Owner(ctx, schedule)
	if err != nil {
		return pluginserve.Owner{}, err
	}
	if !ok {
		return pluginserve.Owner{}, fmt.Errorf("%w: pipeline %q has no tools on and is not served from outside Marmot", pluginserve.ErrNotConnected, source)
	}
	return owner, nil
}

// reachesReplicas reports whether this replica can pass a tool on to the one that runs the local runner.
func (s *localRunnerSetup) reachesReplicas() bool {
	return s.cfg.Query.Enabled && s.cfg.Query.Serve.Enabled || s.cfg.Query.Serve.ReplicaAddress != ""
}

// open returns the hub for the local runner to connect to. Without a shared one it listens on loopback alone, unless other replicas must reach it.
func (s *localRunnerSetup) open(ctx context.Context) (*localrunner.Serving, error) {
	store := pluginserve.NewStore(s.db)
	if s.hub != nil {
		return s.serving(store, s.keyring, s.hub, func() {}), nil
	}
	keyring, err := pluginserve.LoadKeyring(ctx, store, s.encryptor, serveKeyConfig(s.cfg))
	if err != nil {
		return nil, err
	}
	hubCfg := pluginserve.HubConfig{ListenAddress: "127.0.0.1:0", MayRunTool: s.runner.MayRunTool}
	if s.cfg.Query.Serve.ReplicaAddress != "" {
		_, port, err := net.SplitHostPort(s.cfg.Query.Serve.ListenAddress)
		if err != nil {
			return nil, fmt.Errorf("query.serve.listen_address is not valid: %w", err)
		}
		hubCfg = pluginserve.HubConfig{ListenAddress: s.cfg.Query.Serve.ListenAddress, ReplicaAddress: serveReplicaAddress(s.cfg, port), MayRunTool: s.runner.MayRunTool}
	}
	hub := pluginserve.NewHub(keyring, store, s.owners, s.principals, hubCfg)
	if err := hub.Start(); err != nil {
		hub.Stop()
		return nil, err
	}
	return s.serving(store, keyring, hub, hub.Stop), nil
}

func (s *localRunnerSetup) serving(store *pluginserve.Store, keyring *pluginserve.Keyring, hub *pluginserve.Hub, stop func()) *localrunner.Serving {
	return &localrunner.Serving{
		Hub: hub, Keyring: keyring, Close: stop,
		Enroller: pluginserve.NewEnroller(keyring, store, s.schedules, loopbackAddress(hub.Addr()), ""),
	}
}

// loopbackAddress is how a process on this machine reaches a listener: over loopback when it listens on every address, else on the one it has.
func loopbackAddress(addr net.Addr) string {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok || !tcp.IP.IsUnspecified() {
		return addr.String()
	}
	host := "127.0.0.1"
	if tcp.IP.To4() == nil {
		// A listener on [::] takes IPv4 too on most systems and IPv6 on all of them.
		host = "::1"
	}
	return net.JoinHostPort(host, fmt.Sprint(tcp.Port))
}

func serveKeyConfig(cfg *config.Config) pluginserve.KeyConfig {
	return pluginserve.KeyConfig{CAKeyURI: cfg.Query.Serve.CAKeyURI, SigningKeyURI: cfg.Query.Serve.SigningKeyURI, ApprovalKeyURI: cfg.Query.Serve.ApprovalKeyURI}
}

// serveReplicaAddress is where other replicas reach this one. An address without a port, such as a pod IP, uses the listen port; JoinHostPort brackets IPv6 addresses.
func serveReplicaAddress(cfg *config.Config, port string) string {
	address := cfg.Query.Serve.ReplicaAddress
	if _, _, err := net.SplitHostPort(address); err != nil && address != "" {
		address = net.JoinHostPort(address, port)
	}
	return address
}

// StartLocalRunner lets the local runner start once a pipeline has a tool or trigger switched on. Until then it only looks.
func (s *Server) StartLocalRunner() {
	if s.localRunner == nil {
		return
	}
	s.localRunner.Start()
	if state := s.localRunner.State(); state.Status == localrunner.StatusDisabled {
		log.Info().Msg("The local runner is switched off (plugins.local_runner.enabled); plugin tools run only on runners of your own")
	}
}

// LocalRunner is the local runner, for its state and what is switched on.
func (s *Server) LocalRunner() *localrunner.Runner { return s.localRunner }
