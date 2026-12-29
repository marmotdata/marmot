package cmd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	v1 "github.com/marmotdata/marmot/internal/api/v1"
	adminAPI "github.com/marmotdata/marmot/internal/api/v1/admin"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/staticfiles"
	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/telemetry"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

var (
	cfgFile string
)

func init() {
	rootCmd.AddCommand(runCmd)
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is ./config.yaml)")
}

var runCmd = &cobra.Command{
	Use:   "run",
	Short: "Start an instance of the Marmot Server",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runMarmot(cmd)
	},
}

const (
	// drainRequests is how long requests under way may take to finish when the server stops.
	drainRequests = 5 * time.Second
	// stopServices bounds stopping everything else. The local runner comes first and gives a running tool ten seconds.
	stopServices = 18 * time.Second
	// closeDatabaseTimeout bounds waiting for the last connections in use.
	closeDatabaseTimeout = 2 * time.Second
)

// serveUntil runs srv with listen until ctx ends, then lets requests finish, runs stop and returns. A server that fails to listen returns its error after stop, so nothing it started is left behind.
func serveUntil(ctx context.Context, srv *http.Server, listen func() error, stop func()) error {
	failed := make(chan error, 1)
	// Unguarded: net/http ends the panics of its requests, and without the listener there is no server
	go func() { failed <- listen() }()
	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
		log.Info().Msg("Stopping Marmot")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), drainRequests)
		defer cancel()
		if serr := srv.Shutdown(shutdownCtx); serr != nil {
			// Streams such as the console's live updates never finish by themselves.
			_ = srv.Close()
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); stop() }()
	select {
	case <-done:
	case <-time.After(stopServices):
		log.Warn().Msg("Something was still stopping when the time ran out; leaving it")
	}
	return err
}

// closeDatabase closes the pool, without waiting for ever for a connection something left in use.
func closeDatabase(db *pgxpool.Pool) {
	done := make(chan struct{})
	// Unguarded: the server is ending and this is the last it does
	go func() { defer close(done); db.Close() }()
	select {
	case <-done:
	case <-time.After(closeDatabaseTimeout):
	}
}

// keepKeysFromPlugins has the named variables, which hold models' API keys and chat bots' tokens, left out of what plugins and the local runner are started with. It says so once, since a plugin may have been signing in with one of them. Only a variable that is set is named, because someone may have written the key itself where its name belongs.
func keepKeysFromPlugins(names []string) {
	plugin.KeepFromPlugins(names)
	var set []string
	for _, name := range names {
		if os.Getenv(name) != "" && !strings.HasPrefix(name, "MARMOT_") {
			set = append(set, name)
		}
	}
	if len(set) > 0 {
		log.Info().Strs("variables", set).Msg("Plugins are not given these environment variables, which hold API keys of models or tokens of chat bots. A plugin that signed in with one needs a credential of its own in its pipeline's configuration")
	}
}

func runMarmot(_ *cobra.Command) error {
	cfg, err := config.Load(cfgFile)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	level, err := zerolog.ParseLevel(cfg.Logging.Level)
	if err != nil {
		return fmt.Errorf("invalid log level: %w", err)
	}
	zerolog.SetGlobalLevel(level)

	if cfg.Logging.Format == "console" {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stdout})
	}

	keepKeysFromPlugins(append(cfg.Models.APIKeyEnvNames(), cfg.Chat.TokenEnvNames()...))
	configModels, err := modelconn.FromConfig(cfg.Models)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	chatBots, err := chatops.FromConfig(cfg.Chat, v1.ChatPlatforms()...)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	println("Starting Marmot...")
	ctx := context.Background()

	db, err := initializeDatabase(ctx, cfg)
	if err != nil {
		return fmt.Errorf("Failed to initialize database: %v", err)
	}
	defer closeDatabase(db)
	defer plugin.EndPlugins()
	if err := useEncryptionKeyFile(ctx, cfg, db); err != nil {
		return err
	}
	if err := prepareSetup(ctx, cfg, db); err != nil {
		return err
	}

	// Telemetry
	if cfg.Telemetry.Enabled {
		log.Info().Msg("Anonymous telemetry enabled — learn more: https://marmotdata.io/docs/configure/telemetry — disable with telemetry.enabled: false or MARMOT_TELEMETRY_ENABLED=false")
	}

	// Lookup counters feed the anonymous telemetry payload; recorder is always
	// installed so handlers can call it unconditionally. The flusher + store
	// are only wired up when telemetry is enabled — otherwise counters just
	// accumulate in memory (bounded: ~14 keys) and are never persisted.
	lookupsRecorder := lookups.NewRecorder()
	var lookupsStore lookups.Store
	var lookupsFlusher *lookups.Flusher
	if cfg.Telemetry.Enabled {
		installID, err := telemetry.GetOrCreateInstallID(ctx, db)
		if err != nil {
			log.Warn().Err(err).Msg("lookups: could not resolve install ID; counters won't be persisted")
		} else {
			lookupsStore = lookups.NewPostgresStore(db)
			lookupsFlusher = lookups.NewFlusher(lookupsRecorder, lookupsStore, installID, lookups.DefaultFlushInterval)
			lookupsFlusher.Start(ctx)
		}
	}

	mux := http.NewServeMux()
	adminAPI.SetVersion(Version)
	plugin.SetHostVersion(Version)
	mcp.Version = Version
	server := v1.New(cfg, db, lookupsRecorder)
	if err := server.ModelConnections().UseConfig(ctx, configModels); err != nil {
		return err
	}
	server.RegisterRoutes(mux)

	communityPlugins := server.CommunityPlugins()
	telemetryCfg := telemetry.CollectorConfig{
		Enabled:  cfg.Telemetry.Enabled,
		Endpoint: cfg.Telemetry.Endpoint,
		Interval: time.Duration(cfg.Telemetry.Interval) * time.Second,
		Version:  Version,
		// Only plugins the public registry lists are named; the rest stay counted as community_other.
		CommunityPlugins: func(ctx context.Context) []telemetry.CommunityPlugin {
			var out []telemetry.CommunityPlugin
			for _, p := range communityPlugins.ListedPlugins(ctx) {
				out = append(out, telemetry.CommunityPlugin{ID: p.ID, Version: p.Version})
			}
			return out
		},
	}
	collector := telemetry.NewCollector(db, telemetryCfg, lookupsStore)
	// Unguarded: Run ends its own panics
	go collector.Run(ctx)
	if lookupsFlusher != nil {
		defer lookupsFlusher.Stop()
	}

	if cfg.Metrics.Enabled {
		metricsMux := newMetricsMux(cfg)
		// Unguarded: net/http ends the panics of its requests
		go func() {
			metricsAddr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Metrics.Port)
			log.Info().Str("address", metricsAddr).Bool("pprof", cfg.Metrics.Pprof.Enabled).Msg("Metrics server started")

			metricsSrv := &http.Server{
				Addr:              metricsAddr,
				Handler:           metricsMux,
				ReadHeaderTimeout: 10 * time.Second,
			}
			if err := metricsSrv.ListenAndServe(); err != nil {
				log.Error().Err(err).Msg("Metrics server failed")
			}
		}()
	} else if cfg.Metrics.Pprof.Enabled {
		log.Warn().Msg("metrics.pprof.enabled has no effect while metrics.enabled is false, because pprof is only served on the metrics port")
	}
	if len(cfg.Metrics.OwnerMetadataFields) > 0 {
		log.Warn().Msg("metrics.owner_metadata_fields is deprecated and has no effect: Insights counts the users and teams added as asset owners; remove the setting")
	}

	handler, err := newMainHandler(mux, cfg)
	if err != nil {
		return err
	}

	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	// Until here a signal ends the process as it always does. From here the first stops the server cleanly; the handler is then removed, so a second one ends the process at once.
	stopCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	// Unguarded: it only cancels a context
	context.AfterFunc(stopCtx, stopSignals)
	// Unguarded: the server is ending
	context.AfterFunc(stopCtx, server.StopRuns)
	server.StartAgents()
	server.StartChat(chatBots)
	server.StartLocalRunner()

	if cfg.Server.TLS != nil {
		tlsCfg, err := cfg.Server.TLS.ToServerTLSConfig()
		if err != nil {
			server.LocalRunner().Stop()
			return fmt.Errorf("configuring server TLS: %w", err)
		}

		log.Info().
			Str("address", addr).
			Str("swagger_ui", fmt.Sprintf("https://%s/swagger/index.html", addr)).
			Msg("Server started (TLS)")

		srv := &http.Server{
			Addr:              addr,
			Handler:           handler,
			TLSConfig:         tlsCfg,
			ReadHeaderTimeout: 10 * time.Second,
		}
		return serveUntil(stopCtx, srv, func() error { return srv.ListenAndServeTLS("", "") }, server.Stop)
	}

	log.Info().
		Str("address", addr).
		Str("swagger_ui", fmt.Sprintf("http://%s/swagger/index.html", addr)).
		Msg("Server started")

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return serveUntil(stopCtx, srv, srv.ListenAndServe, server.Stop)
}

// newMainHandler adds the console to a mux that already holds the API routes and wraps it in the server's middleware; it never mounts pprof, which is only served on the metrics port.
func newMainHandler(mux *http.ServeMux, cfg *config.Config) (http.Handler, error) {
	staticHandler := staticfiles.New()
	if err := staticHandler.SetupRoutes(mux); err != nil {
		return nil, fmt.Errorf("failed to setup static file handler: %w", err)
	}
	return securityHeaders(common.LimitRequestBodies(apiPaths(common.AnswerFaults(mux)), bodyLimits(cfg)), cfg.Server.CustomResponseHeaders), nil
}

// bodyLimits holds every route to server.max_request_body_bytes and server.request_body_timeout except an ingestion run's batch, which carries everything the run found in one request and so has server.max_ingest_body_bytes and server.ingest_body_timeout.
func bodyLimits(cfg *config.Config) common.BodyLimits {
	return common.BodyLimits{
		Default: common.BodyLimit{
			Bytes: orDefault(cfg.Server.MaxRequestBodyBytes, config.DefaultMaxRequestBodyBytes), Setting: "server.max_request_body_bytes",
			Timeout: seconds(cfg.Server.RequestBodyTimeout, config.DefaultRequestBodyTimeout), TimeoutSetting: "server.request_body_timeout",
		},
		Routes: map[string]common.BodyLimit{
			apiRunsAssetsBatch: {
				Bytes: orDefault(cfg.Server.MaxIngestBodyBytes, config.DefaultMaxIngestBodyBytes), Setting: "server.max_ingest_body_bytes",
				Timeout: seconds(cfg.Server.IngestBodyTimeout, config.DefaultIngestBodyTimeout), TimeoutSetting: "server.ingest_body_timeout",
			},
		},
	}
}

// seconds turns a setting in seconds into a duration, using def when it is unset.
func seconds(n, def int) time.Duration {
	if n <= 0 {
		n = def
	}
	return time.Duration(n) * time.Second
}

func orDefault(n, def int64) int64 {
	if n <= 0 {
		return def
	}
	return n
}

// newMetricsMux builds the metrics port's mux: Prometheus metrics always and the pprof handlers only when metrics.pprof.enabled is set, in which case it also turns on mutex and block profiling at the configured rates.
func newMetricsMux(cfg *config.Config) *http.ServeMux {
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.Handler())
	if !cfg.Metrics.Pprof.Enabled {
		return metricsMux
	}

	runtime.SetMutexProfileFraction(cfg.Metrics.Pprof.MutexProfileFraction)
	runtime.SetBlockProfileRate(cfg.Metrics.Pprof.BlockProfileRate)
	// pprof.Index also serves the named profiles (heap, allocs, goroutine, mutex, block, threadcreate) under /debug/pprof/<name>.
	metricsMux.HandleFunc("/debug/pprof/", pprof.Index)
	metricsMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	metricsMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	metricsMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	metricsMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	log.Warn().Msg("pprof is enabled on the metrics port; it exposes profiles and the command line, so keep that port private")
	return metricsMux
}

// securityHeaders wraps an http.Handler to set default security headers on every response.
// apiPaths keeps case-shifted API requests off the SPA fallback. ServeMux matches
// paths exactly, so /API/v1/users matches no route and would otherwise be answered
// with the console HTML and a 200.
func apiPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if !strings.HasPrefix(p, "/api/") && strings.HasPrefix(strings.ToLower(p), "/api/") {
			common.RespondError(w, http.StatusNotFound, "Not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// contentSecurityPolicy builds the console's policy. Scripts may only come from Marmot itself or be one of the console's own inline scripts, allowed by hash, so injected markup can never run script and nothing may compile code from strings. Styles keep 'unsafe-inline' because components set style attributes; rendered user content has its styles stripped by the sanitiser. Workers may also start from blob: URLs, which only the console's own scripts can create, so large lineage graphs lay out off the main thread.
func contentSecurityPolicy(scriptHashes []string) string {
	scriptSrc := "'self'"
	for _, h := range scriptHashes {
		scriptSrc += " " + h
	}
	return "default-src 'self'; script-src " + scriptSrc + "; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self'; connect-src 'self' ws: wss:; worker-src 'self' blob:; object-src 'none'; base-uri 'self'; frame-ancestors 'self'"
}

func securityHeaders(next http.Handler, custom map[string]string) http.Handler {
	csp := contentSecurityPolicy(staticfiles.InlineScriptHashes())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// API bodies are account data. Set here rather than in RespondJSON so it also covers the 404 fallback and handlers that write a bare 204, and so no browser or shared cache keeps a response after sign-out. Case-insensitive so the case-shifted 404 from apiPaths is covered too.
		if strings.HasPrefix(strings.ToLower(r.URL.Path), "/api/") {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Vary", "Authorization")
		}
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")

		// The page of a link for people outside Marmot is for whoever has the link, not for search engines
		if strings.TrimSuffix(r.URL.Path, "/") == "/p" {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			w.Header().Set("Referrer-Policy", "no-referrer")
		}

		for key, value := range custom {
			w.Header().Set(key, value)
		}

		next.ServeHTTP(w, r)
	})
}

func initializeDatabase(ctx context.Context, cfg *config.Config) (*pgxpool.Pool, error) {
	poolConfig, err := pgxpool.ParseConfig(cfg.BuildDSN())
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}

	poolConfig.MaxConns = safeInt32(cfg.Database.MaxConns)
	poolConfig.MinConns = safeInt32(cfg.Database.IdleConns)
	poolConfig.MaxConnLifetime = time.Duration(cfg.Database.ConnLifetime) * time.Minute
	poolConfig.ConnConfig.OnNotice = postgres.LogNotice

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("creating connection pool: %w", err)
	}

	if err := waitForDatabase(ctx, pool, cfg.Database.PasswordFile); err != nil {
		pool.Close()
		return nil, err
	}

	setup := postgres.NewSetup(pool)
	given, hash := firstPassword(cfg)
	used := false
	if hash != nil {
		setup.WithFirstPassword(func() (string, error) { used = true; return hash() })
	} else if cfg.SetupLinks() {
		setup.WithoutFirstPassword()
	}
	if err := setup.Initialize(ctx); err != nil {
		return nil, fmt.Errorf("initializing database: %w", err)
	}
	if hash != nil && !used {
		if err := setGivenPassword(ctx, cfg, pool, given, hash); err != nil {
			pool.Close()
			return nil, err
		}
	}

	return pool, nil
}

const (
	// databaseWaitTimeout is how long startup waits for the database to come up.
	databaseWaitTimeout = 2 * time.Minute
	// pgCannotConnectNow is the SQLSTATE of a server still starting up.
	pgCannotConnectNow = "57P03"
	// pgInvalidPassword is the SQLSTATE of a refused password.
	pgInvalidPassword = "28P01"
)

// waitForDatabase pings until the database answers. When Marmot and Postgres
// start together, as in Docker Compose or a Cloud instance waking from sleep,
// one long ping sits in TCP's connect backoff for seconds after the database
// is up; attempts a second apart connect within a second of it. An
// error the server reports, a wrong password or a missing database, will not
// fix itself and fails at once, except that the server is still starting.
func waitForDatabase(ctx context.Context, pool *pgxpool.Pool, passwordFile string) error {
	ctx, cancel := context.WithTimeout(ctx, databaseWaitTimeout)
	defer cancel()
	for attempt := 1; ; attempt++ {
		// Short at first, so a database that has just come up is found
		// at once; longer after, so one that is slow to connect still can.
		pingCtx, pingCancel := context.WithTimeout(ctx, min(time.Duration(attempt)*2*time.Second, 30*time.Second))
		err := pool.Ping(pingCtx)
		pingCancel()
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if passwordFile != "" && errors.As(err, &pgErr) && pgErr.Code == pgInvalidPassword {
			return fmt.Errorf("the database refused the password in %s: put the password it was set up with in that file, or change the database's own password to the one in it: %w", passwordFile, err)
		}
		if errors.As(err, &pgErr) && pgErr.Code != pgCannotConnectNow {
			return fmt.Errorf("pinging database: %w", err)
		}
		if attempt == 1 {
			log.Info().Err(err).Msg("Waiting for the database")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("pinging database: %w", err)
		case <-time.After(time.Second):
		}
	}
}

func safeInt32(v int) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < 0 {
		return 0
	}
	return int32(v) //nolint:gosec // G115: bounds checked above
}
