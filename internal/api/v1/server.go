package v1

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/api/v1/assets"
	"github.com/marmotdata/marmot/internal/api/v1/health"
	workloadidentityAPI "github.com/marmotdata/marmot/internal/api/v1/workloadidentity"
	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops/converse"
	"github.com/marmotdata/marmot/internal/integrations/githubapp"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/integrations/oauthconnect"
	"github.com/marmotdata/marmot/internal/integrations/signin"

	"github.com/marmotdata/marmot/internal/api/auth"
	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	adminAPI "github.com/marmotdata/marmot/internal/api/v1/admin"
	agentsAPI "github.com/marmotdata/marmot/internal/api/v1/agents"
	answersAPI "github.com/marmotdata/marmot/internal/api/v1/answers"
	assetrulesAPI "github.com/marmotdata/marmot/internal/api/v1/assetrules"
	assistantAPI "github.com/marmotdata/marmot/internal/api/v1/assistant"
	chatAPI "github.com/marmotdata/marmot/internal/api/v1/chat"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/api/v1/dataproducts"
	queryAPI "github.com/marmotdata/marmot/internal/api/v1/dataquery"
	docsAPI "github.com/marmotdata/marmot/internal/api/v1/docpages"
	githubconnectAPI "github.com/marmotdata/marmot/internal/api/v1/githubconnect"
	"github.com/marmotdata/marmot/internal/api/v1/glossary"
	homeAPI "github.com/marmotdata/marmot/internal/api/v1/home"
	hostidentityAPI "github.com/marmotdata/marmot/internal/api/v1/hostidentity"
	knowledgeAPI "github.com/marmotdata/marmot/internal/api/v1/knowledge"
	landAPI "github.com/marmotdata/marmot/internal/api/v1/land"
	"github.com/marmotdata/marmot/internal/api/v1/lineage"
	mcpAPI "github.com/marmotdata/marmot/internal/api/v1/mcp"
	metricsAPI "github.com/marmotdata/marmot/internal/api/v1/metrics"
	modelsAPI "github.com/marmotdata/marmot/internal/api/v1/models"
	notificationsAPI "github.com/marmotdata/marmot/internal/api/v1/notifications"
	oauthconnectAPI "github.com/marmotdata/marmot/internal/api/v1/oauthconnect"
	pagesAPI "github.com/marmotdata/marmot/internal/api/v1/pages"
	pipelinetoolsAPI "github.com/marmotdata/marmot/internal/api/v1/pipelinetools"
	"github.com/marmotdata/marmot/internal/api/v1/plugins"
	serveAPI "github.com/marmotdata/marmot/internal/api/v1/pluginserve"
	recentAPI "github.com/marmotdata/marmot/internal/api/v1/recent"
	rolesAPI "github.com/marmotdata/marmot/internal/api/v1/roles"
	"github.com/marmotdata/marmot/internal/api/v1/runs"
	schedulesAPI "github.com/marmotdata/marmot/internal/api/v1/schedules"
	searchAPI "github.com/marmotdata/marmot/internal/api/v1/search"
	serviceaccountsAPI "github.com/marmotdata/marmot/internal/api/v1/serviceaccounts"
	subscriptionsAPI "github.com/marmotdata/marmot/internal/api/v1/subscriptions"
	suggestionsAPI "github.com/marmotdata/marmot/internal/api/v1/suggestions"
	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/api/v1/teams"
	"github.com/marmotdata/marmot/internal/api/v1/ui"
	"github.com/marmotdata/marmot/internal/api/v1/users"
	webhooksAPI "github.com/marmotdata/marmot/internal/api/v1/webhooks"
	"github.com/marmotdata/marmot/internal/core/accessexpiry"
	actionsService "github.com/marmotdata/marmot/internal/core/actions"
	agentService "github.com/marmotdata/marmot/internal/core/agent"
	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	assetruleService "github.com/marmotdata/marmot/internal/core/assetrule"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/core/assistant"
	authService "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/datapage"
	dataproductService "github.com/marmotdata/marmot/internal/core/dataproduct"
	queryService "github.com/marmotdata/marmot/internal/core/dataquery"
	docsService "github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/enrichment"
	"github.com/marmotdata/marmot/internal/core/firstquestions"
	glossaryService "github.com/marmotdata/marmot/internal/core/glossary"
	coreHealth "github.com/marmotdata/marmot/internal/core/health"
	homeService "github.com/marmotdata/marmot/internal/core/home"
	knowledgeService "github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/land"
	"github.com/marmotdata/marmot/internal/core/learned"
	lineageService "github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	notificationService "github.com/marmotdata/marmot/internal/core/notification"
	recentService "github.com/marmotdata/marmot/internal/core/recent"
	roleService "github.com/marmotdata/marmot/internal/core/role"
	runService "github.com/marmotdata/marmot/internal/core/runs"
	searchService "github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	serviceaccountService "github.com/marmotdata/marmot/internal/core/serviceaccount"
	settingsService "github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/sourcetext"
	"github.com/marmotdata/marmot/internal/core/subscription"
	"github.com/marmotdata/marmot/internal/core/suggest"
	"github.com/marmotdata/marmot/internal/core/sysinfo"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/tasks"
	teamService "github.com/marmotdata/marmot/internal/core/team"
	userService "github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/core/webaddresses"
	webhookService "github.com/marmotdata/marmot/internal/core/webhook"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/internal/metrics"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	operatorSync "github.com/marmotdata/marmot/internal/operator/sync"
	"github.com/marmotdata/marmot/internal/plugin"
	communityApprovals "github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/install"
	pluginUpdates "github.com/marmotdata/marmot/internal/plugin/updates"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/search/elasticsearch"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/internal/websocket"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

// @title Marmot API
// @version 0.1
// @description API for interacting with Marmot
// @license.name MIT
// @license.url https://opensource.org/license/MIT

// @securityDefinitions.apikey ApiKeyAuth
// @in header
// @name X-API-Key

// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Type "Bearer" followed by a space and JWT.

type Server struct {
	config         *config.Config
	localRunner    *localrunner.Runner
	pluginSockets  *plugin.SocketDir
	actions        *actionsSetup
	metricsService *metrics.Service
	wsHub          *websocket.Hub
	scheduler      *runService.Scheduler

	// Data product membership evaluation
	membershipService    *dataproductService.MembershipService
	membershipReconciler *dataproductService.Reconciler

	// Notices for API keys and grants about to expire
	accessExpiry *accessexpiry.Runner

	// Retires suggested facts nobody confirmed and flags those about something that changed
	knowledgeUpkeep *knowledgeService.Upkeep
	// tableChecks is nil where data queries are switched off.
	tableChecks *tablefacts.Checker
	places      *land.Refresher

	// Asset rule membership evaluation
	assetRuleMembershipService *assetruleService.MembershipService
	assetRuleReconciler        *assetruleService.Reconciler

	// Notification service
	notificationService *notificationService.Service

	// Webhook dispatcher
	webhookDispatcher *webhookService.Dispatcher

	// Elasticsearch
	esIndexer   *elasticsearch.Client
	syncService *searchService.IndexSyncService
	// searchRepair reindexes by itself when Elasticsearch missed changes or is filled by an earlier release
	searchRepair *background.SingletonTask
	// documentWords has searches read the documents stored by a release that did not
	documentWords *background.SingletonTask
	// addressesRead keeps what the texts of assets point at
	addressesRead *background.SingletonTask
	// wouldHelp counts what those point at and nobody connected
	wouldHelp *background.SingletonTask

	// Operator Run CRD syncer
	operatorSyncer *operatorSync.Syncer

	// Long-running plugin processes that serve data queries
	pluginInstances *plugin.InstanceManager
	// pluginVersions keeps core plugins at the version the cluster chose, nil when plugin updates could not be set up.
	pluginVersions     *pluginUpdates.Manager
	stopPluginVersions context.CancelFunc

	// Accepts plugins that serve queries from outside Marmot
	serveHub *pluginserve.Hub

	// communityPlugins owns the community plugins this server runs
	communityPlugins *communityApprovals.Manager

	// modelConnections keeps the language models the assistant and agents use
	modelConnections *modelconn.Service

	// assistant answers people on the connected model; it calls the routes RegisterRoutes sets up
	assistant *assistant.Service
	// pages keeps the pages people make from its answers
	pages *datapage.Service

	// agents runs the agents people made, or is nil where they are switched off
	agents *tasks.Service

	// chat is the bots people ask Marmot through, which are listened to once StartChat is called
	chat     *chatSetup
	chatGate *chatGate

	handlers []interface{ Routes() []common.Route }
}

// outside is what a server reaches outside itself, which tests put something of their own in place of.
type outside struct {
	platforms []chat.Platform
	hub       func(runner *localrunner.Runner, runnerEnabled bool, serveHub *pluginserve.Hub) actionsService.Hub
}

// New puts a server together and starts what it does in the background. Nothing listens to chat or runs an agent until StartChat and StartAgents.
func New(config *config.Config, db *pgxpool.Pool, lookupsRecorder lookups.Recorder) *Server {
	return newServer(config, db, lookupsRecorder, outside{platforms: ChatPlatforms(), hub: toolHub})
}

func newServer(config *config.Config, db *pgxpool.Pool, lookupsRecorder lookups.Recorder, out outside) *Server {
	guardPluginFiles(config)

	metricsStore := metrics.NewPostgresStore(db)
	metricsService := metrics.NewService(metricsStore, db)
	metricsService.Start(context.Background())
	recorder := metricsService.GetRecorder()

	assetRepo := asset.NewPostgresRepository(db, recorder, asset.WithProtects(asset.Protects{Label: sensitivity.Protects, ColumnNote: sensitivity.NoteProtects}))
	userRepo := userService.NewPostgresRepository(db)
	lineageRepo := lineageService.NewPostgresRepository(db)
	assetDocsRepo := assetdocs.NewPostgresRepository(db)
	authRepo := authService.NewPostgresRepository(db)
	runRepo := runService.NewPostgresRepository(db)
	glossaryRepo := glossaryService.NewPostgresRepository(db, recorder)
	searchRepo := searchService.NewPostgresRepository(db, recorder)
	dataProductRepo := dataproductService.NewPostgresRepository(db, recorder)

	assetSvc := asset.NewService(assetRepo)
	settingsStore := settingsService.NewPostgresStore(db)
	userSvc := userService.NewService(userRepo, userService.WithSettings(settingsStore))
	common.SetLastSeenTracker(userService.NewLastSeenTracker(userRepo))
	audience := authService.NewFlatAudience(db)
	common.SetAudienceResolver(audience)
	common.SetChatWrites(chatWrites())
	roleStore := roleService.NewPostgresStore(db)
	roleSvc := roleService.NewService(roleStore)
	serviceAccountStore := serviceaccountService.NewPostgresRepository(db)
	serviceAccountSvc := serviceaccountService.NewService(serviceAccountStore)
	lineageSvc := lineageService.NewService(lineageRepo, assetSvc)
	agentRepo := agentService.NewPostgresRepository(db)
	agentSvc := agentService.NewService(agentRepo, assetSvc, lineageSvc)
	assetDocsSvc := assetdocs.NewService(assetDocsRepo)
	// Grants tie OAuth client tokens to the person's consent, so revoking a connected app ends its tokens before they expire
	oauthGrants := marmotOAuth2.NewPostgresGrantRepository(db, authService.TokenTTL)
	// The session signing key is kept encrypted with the server encryption key, so reading the database alone cannot mint sign-ins
	var signingKeyEnc *crypto.Encryptor
	if config.Server.EncryptionKey != "" {
		var err error
		if signingKeyEnc, err = runService.GetEncryptor(config); err != nil {
			log.Fatal().Err(err).Msg("Failed to initialize encryption - invalid encryption key")
		}
	}
	if err := authService.PrepareSigningKey(context.Background(), authRepo, signingKeyEnc); err != nil {
		if errors.Is(err, authService.ErrSigningKeyUnreadable) {
			log.Fatal().Err(err).Msg("This database was used with an encryption key this server was not given. Put that key back in server.encryption_key or server.encryption_key_file. If it is lost, see https://marmotdata.io/docs/Configure#lost-encryption-key")
		}
		log.Fatal().Err(err).Msg("Failed to prepare the session signing key")
	}
	// Signed-out tokens are refused before they expire rather than only being forgotten by the browser
	authSvc := authService.NewService(authRepo, userSvc,
		authService.WithGrantChecker(oauthGrants),
		authService.WithRevocationStore(authService.NewPostgresRevocationStore(db)),
		authService.WithSigningKeyEncryptor(signingKeyEnc))
	glossarySvc := glossaryService.NewService(glossaryRepo)
	sourceTexts := sourcetext.New(assetDocsSvc, assetSvc)
	runsSvc := runService.NewService(runRepo, assetSvc, lineageSvc, glossarySvc, assetDocsSvc, recorder)
	teamRepo := teamService.NewPostgresRepository(db)
	teamSvc := teamService.NewService(teamRepo)
	searchService.RegisterGate(searchService.ResultTypeTask, "tasks", "view")
	dataProductSvc := dataproductService.NewService(dataProductRepo)
	docsRepo := docsService.NewPostgresRepository(db)
	docsSvc := docsService.NewService(docsRepo)
	notificationRepo := notificationService.NewPostgresRepository(db)
	notificationSvc := notificationService.NewService(
		notificationRepo,
		&teamMembershipAdapter{teamSvc: teamSvc},
		notificationService.WithDB(db),
		notificationService.WithUserPreferencesProvider(&userPreferencesAdapter{userSvc: userSvc, db: db}),
	)
	notificationSvc.Start(context.Background())
	// Expiry notices for credentials; an edition with its own grants adds a source for those to the same runner
	accessExpiry := accessexpiry.NewRunner(db, notificationSvc,
		accessexpiry.NewKeySource(db, accessexpiry.RoleHolders(db, "service_accounts", "manage")))
	subscriptionRepo := subscription.NewPostgresRepository(db)
	subscriptionSvc := subscription.NewService(subscriptionRepo)
	membershipRepo := dataproductService.NewPostgresMembershipRepository(db, recorder)
	membershipSvc := dataproductService.NewMembershipService(
		dataProductRepo,
		membershipRepo,
		assetSvc,
		&dataproductService.MembershipConfig{
			MaxWorkers:    5,
			BatchSize:     50,
			FlushInterval: 500 * time.Millisecond,
		},
	)
	membershipReconciler := dataproductService.NewReconciler(membershipSvc, &dataproductService.ReconcilerConfig{
		Interval: 30 * time.Minute,
		DB:       db,
	})

	// Asset rule services
	enrichmentEvaluator := enrichment.NewEvaluator(db)
	assetRuleRepo := assetruleService.NewPostgresRepository(db, recorder)
	assetRuleMemberRepo := assetruleService.NewPostgresMembershipRepository(db, recorder)
	assetRuleMemberSvc := assetruleService.NewMembershipService(
		assetRuleRepo,
		assetRuleMemberRepo,
		enrichmentEvaluator,
		&assetruleService.MembershipConfig{
			MaxWorkers:    5,
			BatchSize:     50,
			FlushInterval: 500 * time.Millisecond,
		},
	)
	assetRuleReconciler := assetruleService.NewReconciler(assetRuleMemberSvc, &assetruleService.ReconcilerConfig{
		Interval: 30 * time.Minute,
		DB:       db,
	})
	assetRuleSvc := assetruleService.NewService(assetRuleRepo, assetRuleMemberRepo, enrichmentEvaluator, assetRuleMemberSvc)

	// Start membership evaluation services
	membershipSvc.Start(context.Background())
	membershipReconciler.Start(context.Background())
	assetRuleMemberSvc.Start(context.Background())
	assetRuleReconciler.Start(context.Background())
	accessExpiry.Start(context.Background())

	// Register membership service with asset service for event hooks
	assetSvc.SetMembershipObserver(membershipSvc)
	assetSvc.AddMembershipObserver(assetRuleMemberSvc)

	// Register membership service with data product service for rule event hooks
	dataProductSvc.SetRuleObserver(membershipSvc)

	// Register notification observers
	runNotifier := &runCompletionNotifier{
		notificationSvc: notificationSvc,
		userSvc:         userSvc,
		failedBefore:    runRepo.FailedBefore,
		overtaken:       runRepo.Overtaken,
	}
	runsSvc.SetCompletionObserver(runNotifier)
	assetSvc.SetNotificationObserver(&assetChangeNotifier{
		notificationSvc: notificationSvc,
		teamSvc:         teamSvc,
		lineageSvc:      lineageSvc,
		assetSvc:        assetSvc,
		subscriptionSvc: subscriptionSvc,
	})
	lineageSvc.SetLineageChangeObserver(&lineageChangeNotifier{
		notificationSvc: notificationSvc,
		teamSvc:         teamSvc,
		assetSvc:        assetSvc,
		subscriptionSvc: subscriptionSvc,
	})
	teamSvc.SetMembershipNotifier(&teamMembershipNotifier{
		notificationSvc: notificationSvc,
	})
	docsSvc.SetMentionNotifier(&docsMentionNotifier{
		notificationSvc: notificationSvc,
		userSvc:         userSvc,
		teamSvc:         teamSvc,
	})

	scheduleRepo := runService.NewSchedulePostgresRepository(db)
	scheduleSvc := runService.NewScheduleService(scheduleRepo)

	wsHub := websocket.NewHub(userSvc, authSvc, config)
	wsHub.Start(context.Background())

	jobRunBroadcaster := websocket.NewJobRunBroadcaster(wsHub)
	scheduleSvc.SetBroadcaster(jobRunBroadcaster)

	var scheduleEncryptor *crypto.Encryptor
	encryptionConfigured := config.Server.EncryptionKey != "" || config.Server.AllowUnencrypted
	if config.Server.EncryptionKey != "" {
		var err error
		scheduleEncryptor, err = runService.GetEncryptor(config)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to initialize encryption - invalid encryption key")
		}
		log.Info().Msg("Encryption enabled for pipeline credentials")
		// Before anything can switch a plugin's version, so no switch goes without its pass over the plugin's stored secrets.
		scheduleSvc.WatchPluginVersions(scheduleEncryptor)
	} else {
		if !config.Server.AllowUnencrypted {
			fmt.Fprintln(os.Stderr, "═══════════════════════════════════════════════════════════════")
			fmt.Fprintln(os.Stderr, "⚠️  ENCRYPTION KEY NOT SET")
			fmt.Fprintln(os.Stderr, "═══════════════════════════════════════════════════════════════")
			fmt.Fprintln(os.Stderr, "Pipeline creation and editing is disabled until an encryption key is configured.")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "To generate a key, run:")
			fmt.Fprintln(os.Stderr, "  marmot generate-encryption-key")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Then set it via:")
			fmt.Fprintln(os.Stderr, "  export MARMOT_SERVER_ENCRYPTION_KEY=\"your-generated-key\"")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Or have Marmot make a key and keep it in a file:")
			fmt.Fprintln(os.Stderr, "  export MARMOT_SERVER_ENCRYPTION_KEY_FILE=/path/to/encryption.key")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Or to run WITHOUT encryption (NOT RECOMMENDED):")
			fmt.Fprintln(os.Stderr, "  export MARMOT_SERVER_ALLOW_UNENCRYPTED=true")
			fmt.Fprintln(os.Stderr, "═══════════════════════════════════════════════════════════════")
			log.Warn().Msg("Encryption key not set - pipeline creation/editing disabled")
		} else {
			fmt.Fprintln(os.Stderr, "═══════════════════════════════════════════════════════════════")
			fmt.Fprintln(os.Stderr, "⚠️  WARNING: ENCRYPTION DISABLED")
			fmt.Fprintln(os.Stderr, "═══════════════════════════════════════════════════════════════")
			fmt.Fprintln(os.Stderr, "Pipeline credentials will be stored in PLAINTEXT in the database.")
			fmt.Fprintln(os.Stderr, "This is a SECURITY RISK and should only be used for development.")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "To enable encryption, run:")
			fmt.Fprintln(os.Stderr, "  marmot generate-encryption-key")
			fmt.Fprintln(os.Stderr, "═══════════════════════════════════════════════════════════════")
			log.Warn().Msg("Encryption disabled - credentials stored in plaintext")
		}
	}

	// Download the core plugins this Marmot has installed, which the cache
	// does not hold yet, then register plugins: locally installed ones
	// first, so they shadow the cached core plugins. Run in the background
	// so the HTTP server can bind immediately; the scheduler,
	// plugin-triggering endpoints, and /readyz gate on pluginLoadState
	// until this finishes.
	installOpts := install.Options{Registry: config.Plugins.Registry, Offline: !config.Plugins.Autoinstall}
	pluginVersions, err := newPluginVersions(config, db, installOpts)
	if err != nil {
		log.Error().Err(err).Msg("Plugin updates unavailable; core plugins run the versions this release pins")
	}
	pluginVersionsCtx, stopPluginVersions := context.WithCancel(context.Background())
	ownEndpoints, ownPorts, ownDirs := communityApprovals.OwnAddresses(config)
	communityPlugins := communityApprovals.New(communityApprovals.Config{DB: db, ListenDSN: config.BuildDirectDSN(), Settings: config.Plugins.Community, OwnEndpoints: ownEndpoints, OwnPorts: ownPorts, OwnDirs: ownDirs})
	runsSvc.SetCommunityApprovals(communityPlugins)
	assetSight := sight.ByPermission(userSvc)
	links := assetlinks.New(db, assetSight)
	// One service, so that everybody who asks shares its turns
	answering := answers.New(db, assetSight, userSvc)
	runsSvc.SetIdentifiers(links)
	links.Start(context.Background())
	if pluginVersions != nil {
		// The signed plugin index can withdraw trust from a community plugin; every replica acts on it as it verifies the index.
		pluginVersions.OnCommunityBlocks(communityPlugins.ApplyBlocks)
	}
	// The core plugins this server starts and has to kill leave nothing behind either.
	pluginSockets, err := plugin.NewSocketDir()
	if err != nil {
		log.Warn().Err(err).Msg("Plugins make their sockets in the temp folder itself")
	}
	plugin.UseSocketDir(pluginSockets)
	pluginLoadState := plugin.GetLoadState()
	go func() {
		// Each step ends its own panics, so that one that breaks leaves out none of those after it
		defer fault.Caught(nil, "Loading plugins failed")
		defer pluginLoadState.MarkReady()
		// Versions an admin or the auto-update policy chose, and the plugins installed, are read from Postgres before anything is installed, so a replica never starts on a version the cluster has moved off and every replica downloads the same plugins.
		// Without the manager, which needs only a valid config, every pinned plugin is installed as before.
		installNames := install.CoreNames()
		if pluginVersions != nil {
			if err := fault.Try(nil, "Reading plugin versions failed", func() error { return pluginVersions.Load(pluginVersionsCtx) }); err != nil {
				log.Warn().Err(err).Msg("Failed to read plugin versions; using the versions this release pins")
			}
			if err := fault.Try(nil, "Adding preinstalled plugins failed", func() error { return pluginVersions.Preinstall(pluginVersionsCtx, config.Plugins.Preinstall) }); err != nil {
				log.Warn().Err(err).Msg("Failed to add the plugins plugins.preinstall names")
			}
			installOpts = pluginVersions.InstallOptions()
			installNames = pluginVersions.InstalledNames()
		}
		if config.Plugins.Autoinstall {
			if err := fault.Try(nil, "Installing core plugins failed", func() error { return install.Ensure(context.Background(), installOpts, installNames) }); err != nil {
				log.Warn().Err(err).Msg("Failed to install core plugins; continuing with what is available")
			}
		}
		if err := fault.Try(nil, "Loading external plugins failed", func() error { return install.LoadPlugins(installOpts, installNames) }); err != nil {
			log.Error().Err(err).Msg("Failed to load external plugins")
		}
		if pluginVersions != nil {
			_ = fault.Try(nil, "Keeping plugins at their chosen versions failed and stays off until Marmot restarts", func() error { pluginVersions.MarkLoaded(); pluginVersions.Start(pluginVersionsCtx); return nil })
		}
		// Approved community plugins are installed and registered after the core ones, under their own IDs, which no core plugin can take.
		_ = fault.Try(nil, "Starting community plugins failed and stays off until Marmot restarts", func() error { communityPlugins.Start(pluginVersionsCtx); return nil })
		if scheduleEncryptor != nil {
			if err := fault.Try(nil, "Encrypting plaintext pipeline secrets failed", func() error { return scheduleSvc.EncryptPlaintextSecrets(context.Background(), scheduleEncryptor) }); err != nil {
				log.Error().Err(err).Msg("Failed to encrypt plaintext pipeline secrets")
			}
		}
		n := 0
		if err := fault.Try(nil, "Masking secrets stored in run configs failed", func() (err error) {
			n, err = runRepo.MaskStoredSecrets(context.Background())
			return err
		}); err != nil {
			log.Error().Err(err).Msg("Failed to mask secrets stored in run configs")
		} else if n > 0 {
			log.Info().Int("runs", n).Msg("Masked secrets stored in run configs")
		}
		log.Info().Msg("Plugin loading complete")
	}()

	pluginRegistry := plugin.GetRegistry()

	githubApp, githubProviders := newGitHubConnect(config, settingsStore, scheduleEncryptor)
	// One-click OAuth sign-in for community plugins keeps client secrets and refresh tokens encrypted, so it needs the encryption key; without one it is nil and a pipeline connected through it fails with a clear error.
	communityOAuth := oauthconnect.New(oauthconnect.Config{
		DB:            db,
		Encryptor:     scheduleEncryptor,
		EncryptionKey: encryptionKeyBytes(config),
		Approvals:     communityPlugins,
	})
	githubConnections := signin.New(githubconnect.NewInjector(githubProviders), communityOAuth, communityPlugins)

	schedulerConfig := &runService.SchedulerConfig{
		MaxWorkers:        config.Pipelines.MaxWorkers,
		SchedulerInterval: time.Duration(config.Pipelines.SchedulerInterval) * time.Second,
		LeaseExpiry:       time.Duration(config.Pipelines.LeaseExpiry) * time.Second,
		ClaimExpiry:       time.Duration(config.Pipelines.ClaimExpiry) * time.Second,
		// The query API lists a source's tables from these links, so they are kept whenever data querying is on.
		LinkAssets:  config.Query.Enabled,
		DB:          db,
		Connections: githubConnections,
		Community:   communityPlugins,
	}
	if pluginVersions != nil {
		schedulerConfig.PluginVersions = pluginVersions
	}
	workloadIssuer := newWorkloadIssuer(config, authRepo, scheduleEncryptor, db)
	if workloadIssuer != nil {
		schedulerConfig.IdentityMinter = workloadIssuer
	}
	scheduler := runService.NewScheduler(scheduleSvc, runsSvc, scheduleEncryptor, pluginRegistry, pluginLoadState, schedulerConfig)

	oauthManager := authService.NewOAuthManager()
	oauthManager.SetTeamService(teamSvc)
	oauthManager.SetProviderSwitches(settingsService.Switches{Store: settingsStore})

	if oktaConfig := config.Auth.Okta; oktaConfig != nil && oktaConfig.Enabled {
		if oktaConfig.ClientID != "" && oktaConfig.ClientSecret != "" && oktaConfig.URL != "" {
			oktaProvider, err := authService.NewOktaProvider(config, userSvc, authSvc, teamSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize Okta provider")
			} else {
				oauthManager.RegisterProvider(oktaProvider)
			}
		} else {
			log.Warn().Msg("Incomplete Okta configuration found - provider will not be initialized")
		}
	}

	if googleConfig := config.Auth.Google; googleConfig != nil && googleConfig.Enabled {
		if googleConfig.ClientID != "" && googleConfig.ClientSecret != "" {
			googleProvider, err := authService.NewGoogleProvider(config, userSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize Google provider")
			} else {
				oauthManager.RegisterProvider(googleProvider)
			}
		} else {
			log.Warn().Msg("Incomplete Google configuration found - provider will not be initialized")
		}
	}

	if genericOIDCConfig := config.Auth.GenericOIDC; genericOIDCConfig != nil && genericOIDCConfig.Enabled {
		if genericOIDCConfig.ClientID != "" && genericOIDCConfig.ClientSecret != "" && genericOIDCConfig.URL != "" {
			genericOIDCProvider, err := authService.NewGenericOIDCProvider(config, userSvc, authSvc, teamSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize Generic OIDC provider")
			} else {
				oauthManager.RegisterProvider(genericOIDCProvider)
			}
		} else {
			log.Warn().Msg("Incomplete Generic OIDC configuration found - provider will not be initialized")
		}
	}

	if githubConfig := config.Auth.GitHub; githubConfig != nil && githubConfig.Enabled {
		if githubConfig.ClientID != "" && githubConfig.ClientSecret != "" {
			githubProvider, err := authService.NewGitHubProvider(config, userSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize GitHub provider")
			} else {
				oauthManager.RegisterProvider(githubProvider)
			}
		} else {
			log.Warn().Msg("Incomplete GitHub configuration found - provider will not be initialized")
		}
	}

	if gitlabConfig := config.Auth.GitLab; gitlabConfig != nil && gitlabConfig.Enabled {
		if gitlabConfig.ClientID != "" && gitlabConfig.ClientSecret != "" {
			gitlabProvider, err := authService.NewGitLabProvider(config, userSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize GitLab provider")
			} else {
				oauthManager.RegisterProvider(gitlabProvider)
			}
		} else {
			log.Warn().Msg("Incomplete GitLab configuration found - provider will not be initialized")
		}
	}

	if slackConfig := config.Auth.Slack; slackConfig != nil && slackConfig.Enabled {
		if slackConfig.ClientID != "" && slackConfig.ClientSecret != "" {
			slackProvider, err := authService.NewSlackProvider(config, userSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize Slack provider")
			} else {
				oauthManager.RegisterProvider(slackProvider)
			}
		} else {
			log.Warn().Msg("Incomplete Slack configuration found - provider will not be initialized")
		}
	}

	if keycloakConfig := config.Auth.Keycloak; keycloakConfig != nil && keycloakConfig.Enabled {
		if keycloakConfig.ClientID != "" && keycloakConfig.URL != "" && keycloakConfig.Realm != "" {
			keycloakProvider, err := authService.NewKeycloakProvider(config, userSvc, authSvc, teamSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize Keycloak provider")
			} else {
				oauthManager.RegisterProvider(keycloakProvider)
			}
		} else {
			log.Warn().Msg("Incomplete Keycloak configuration found - provider will not be initialized")
		}
	}

	if auth0Config := config.Auth.Auth0; auth0Config != nil && auth0Config.Enabled {
		if auth0Config.ClientID != "" && auth0Config.ClientSecret != "" && auth0Config.URL != "" {
			auth0Provider, err := authService.NewAuth0Provider(config, userSvc, authSvc, teamSvc)
			if err != nil {
				log.Error().Err(err).Msg("Failed to initialize Auth0 provider")
			} else {
				oauthManager.RegisterProvider(auth0Provider)
			}
		} else {
			log.Warn().Msg("Incomplete Auth0 configuration found - provider will not be initialized")
		}
	}

	common.SetOAuthManager(oauthManager)
	common.SetServiceAccountService(serviceAccountSvc)
	totpService := mfa.NewService(db, scheduleEncryptor, config.Auth.TOTP.Issuer)
	common.SetTOTPService(totpService)

	signingKey, signingKeyErr := authSvc.GetSigningKey(context.Background())
	if signingKeyErr != nil {
		log.Fatal().Err(signingKeyErr).Msg("Failed to get signing key for OAuth2 provider")
	}
	// OAuth flow state lives in Postgres rather than in this process: a sign-in
	// spans four requests and an instance can serve each from a different replica.
	oauthRepo := marmotOAuth2.NewPostgresRepository(db)
	oauthFositeProvider := marmotOAuth2.NewProvider(signingKey, oauthRepo)
	oauthFositeProvider.Grants = oauthGrants
	marmotOAuth2.StartCleanup(context.Background(), oauthRepo, 5*time.Minute)

	// Webhook service for external notifications
	webhookRepo := webhookService.NewPostgresRepository(db)
	webhookRegistry := webhookService.DefaultRegistry()
	webhookDispatcher := webhookService.NewDispatcher(webhookRepo, webhookRegistry, webhookService.DispatcherConfig{
		MaxWorkers: 5,
		QueueSize:  100,
	})
	webhookDispatcher.Start(context.Background())
	webhookSvc := webhookService.NewService(webhookRepo, scheduleEncryptor, webhookDispatcher)
	notificationSvc.SetExternalNotifier(webhookSvc)

	assetDetails := assetdetail.NewStore(db)

	catalogue := sensitivity.NewLookup(assetSvc, assetdetail.NewStore(db), queryAPI.NewSourceSettings(scheduleSvc))
	classifier := sensitivity.NewClassifier(catalogue)
	// Which tables are read is told only while data queries are on
	reads := tablefacts.NewReader(db, assetSvc, assetdetail.NewStore(db), classifier)
	if !config.Query.Enabled {
		reads.WithoutCounts()
	}
	// Which table replaces another is a person's word and no count, so it is told either way
	replaced := func(ctx context.Context, viewer authService.Principal, assetIDs []string) (map[string]*asset.Replaced, error) {
		if sight.IsVisitor(viewer) {
			return nil, nil
		}
		return reads.Replaced(ctx, sight.ByMRN(db, assetSight, viewer), assetIDs...)
	}
	searchSvc := searchService.NewService(searchRepo, searchService.WithReads(reads), searchService.WithReplaced(replaced))
	var finalSearchSvc searchService.Service = searchSvc
	var esClient *elasticsearch.Client
	var syncSvc *searchService.IndexSyncService
	var reindexer *searchService.Reindexer
	documentWords := background.NewSingletonTask(background.SingletonConfig{
		Name: "document-words", DB: db, Interval: searchService.DocumentWordsInterval,
		TaskFn: searchService.NewDocumentFiller(searchRepo).Run,
	})
	documentWords.Start(context.Background())

	addresses, err := webaddresses.NewReader(db, signingKey)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to set up reading what assets point at")
	}
	addressesRead := background.NewSingletonTask(background.SingletonConfig{Name: "web-addresses", DB: db, Interval: webaddresses.Interval, TaskFn: addresses.Run})
	addressesRead.Start(context.Background())

	var searchRepair *background.SingletonTask

	if esConfig := config.Search.Elasticsearch; esConfig != nil && esConfig.Enabled {
		if len(esConfig.Addresses) > 0 {
			var err error
			esClient, err = elasticsearch.NewClient(esConfig)
			answers := err == nil && esClient.Healthy(context.Background())
			if err == nil {
				err = searchRepo.ListUnsent(context.Background(), true)
			}
			if err == nil && !answers {
				// Whether it was ever filled is unknown. A reindex, once it answers, fills it and clears the mark.
				err = searchRepo.MarkMissed(context.Background())
			}
			if err != nil {
				log.Error().Err(err).Msg("Failed to init Elasticsearch - using PostgreSQL only")
				if esClient != nil {
					esClient.Close()
					esClient = nil
				}
			} else {
				timeout := time.Duration(config.Search.Timeout) * time.Second
				if timeout <= 0 {
					timeout = 10 * time.Second
				}
				if answers {
					finalSearchSvc = searchService.NewExternalSearchService(esClient, searchSvc, timeout)
					if err := esClient.CreateIndex(context.Background()); err != nil {
						log.Error().Err(err).Msg("Failed to create Elasticsearch index")
					}
				} else {
					log.Warn().Msg("Elasticsearch unreachable at startup - using PostgreSQL until it answers and is filled")
					finalSearchSvc = searchService.NewExternalSearchServiceOnceFilled(esClient, searchSvc, timeout, searchRepo)
				}

				syncSvc = searchService.NewIndexSyncService(esClient, searchRepo)
				syncSvc.Start(context.Background())

				assetSvc.SetSearchObserver(syncSvc)
				assetDetails.SetSearchObserver(syncSvc)
				glossarySvc.SetSearchObserver(syncSvc)
				teamSvc.SetSearchObserver(syncSvc)
				dataProductSvc.SetSearchObserver(syncSvc)
				docsSvc.SetSearchObserver(docsSearchSyncAdapter{syncSvc})

				reindexer = searchService.NewReindexer(esClient, searchRepo, esConfig.BulkSize)
				reindexBroadcaster := websocket.NewSearchReindexBroadcaster(wsHub)
				reindexer.SetBroadcaster(adminAPI.RecordReindexCompletion(reindexBroadcaster, settingsStore))

				if esConfig.ReindexOnStart && answers {
					go func() {
						defer fault.Caught(nil, "Failed to run startup reindex")
						if err := reindexer.RunOnce(context.Background()); err != nil {
							log.Error().Err(err).Msg("Failed to run startup reindex")
						}
					}()
				}

				searchRepair = background.NewSingletonTask(background.SingletonConfig{
					Name: "search-index-repair", DB: db, Interval: searchService.RepairInterval,
					TaskFn: searchService.NewRepairer(esClient, searchRepo, reindexer).Run,
				})
				searchRepair.Start(context.Background())

				if answers {
					log.Info().Strs("addresses", esConfig.Addresses).Msg("Elasticsearch search enabled")
				}
			}
		}
	} else if err := searchRepo.ListUnsent(context.Background(), false); err != nil {
		log.Warn().Err(err).Msg("Failed to empty the list of changes for a search index that is no longer used")
	}

	// Data queries: a queryable source is an ingestion source with querying switched
	// on, resolved through the schedule service, so one connection both
	// catalogs and answers queries.
	var querySvc queryService.Service
	var pluginInstances *plugin.InstanceManager
	var serveHub *pluginserve.Hub
	var serveEnroller *pluginserve.Enroller
	var serveKeyring *pluginserve.Keyring
	servePrincipals := pluginserve.Principals{Users: userSvc, ServiceAccounts: serviceAccountSvc}
	localRunner := newLocalRunner(config, db, scheduleSvc, scheduleEncryptor, servePrincipals, workloadIssuer, githubProviders)
	if config.Query.Enabled && config.Query.Serve.Enabled {
		serveHub, serveEnroller, serveKeyring = startServeHub(config, db, scheduleSvc, scheduleEncryptor, servePrincipals, localRunner.owners, localRunner.runner.MayRunTool)
		localRunner.hub, localRunner.keyring = serveHub, serveKeyring
	}
	if config.Query.Enabled {
		pluginInstances = plugin.NewInstanceManager(time.Duration(config.Query.InstanceIdleTTL) * time.Second)
		querySvc = queryService.NewService(
			queryService.NewPostgresRepository(db),
			queryAPI.NewScheduleSourceProvider(scheduleSvc),
			assetSvc,
			pluginInstances,
			queryAPI.NewScheduleIngestTrigger(scheduleSvc),
			scheduleEncryptor,
			queryService.Options{
				QueryTimeout:         time.Duration(config.Query.QueryTimeout) * time.Second,
				MaxRowsDefault:       config.Query.MaxRowsDefault,
				MaxRowsCap:           config.Query.MaxRowsCap,
				IngestSourceInterval: time.Duration(config.Query.IngestOnQuerySourceInterval) * time.Second,
				IngestGlobalInterval: time.Duration(config.Query.IngestOnQueryGlobalInterval) * time.Second,
				Lineage:              lineageSvc,
				Served:               servedRunner(serveHub),
				Notifier:             notificationSvc,
				Grantors:             queryGrantors(db),
				PipelineIdentity:     queryPipelineIdentity(workloadIssuer),
				Connections:          githubConnections,
				Replaced:             replaced,
				Sight:                assetSight,
			},
		)
	}

	agentAccess := newAgentAccess(userSvc, serviceAccountSvc)
	agentReporter := tasks.NewNotificationReporter(agentAccess, notificationSvc)
	announcer, gate := converse.NewAnnouncer(actionsService.NewAnnouncer(notificationSvc)), &chatGate{}
	server := &Server{
		config:        config,
		localRunner:   localRunner.runner,
		pluginSockets: pluginSockets,
		actions: newActions(db, localRunner.runner, out.hub(localRunner.runner, config.Plugins.LocalRunner.Enabled, serveHub), authSvc,
			newAgentAnnouncer(db, announcer, agentReporter, agentAccess), gate.mayApprove),
		chatGate:                   gate,
		metricsService:             metricsService,
		wsHub:                      wsHub,
		scheduler:                  scheduler,
		membershipService:          membershipSvc,
		membershipReconciler:       membershipReconciler,
		accessExpiry:               accessExpiry,
		assetRuleMembershipService: assetRuleMemberSvc,
		assetRuleReconciler:        assetRuleReconciler,
		notificationService:        notificationSvc,
		webhookDispatcher:          webhookDispatcher,
		esIndexer:                  esClient,
		syncService:                syncSvc,
		searchRepair:               searchRepair,
		documentWords:              documentWords,
		addressesRead:              addressesRead,
		pluginVersions:             pluginVersions,
		stopPluginVersions:         stopPluginVersions,
		communityPlugins:           communityPlugins,
		modelConnections:           modelconn.NewService(db, settingsStore, scheduleEncryptor),
	}
	server.modelConnections.SetClassifier(classifier)
	measured := measuredFacts(querySvc, db, assetSvc, classifier)
	if measured == nil {
		// What people turned off of what tests showed stays off
		measured = tablefacts.NewReader(db, assetSvc, assetdetail.NewStore(db), classifier).WithoutCounts()
	}
	server.modelConnections.OnRefusal(newRefusalNotice(db, notificationSvc))
	server.modelConnections.Usage().Start(context.Background())
	server.assistant = newAssistant(config, db, server.modelConnections, settingsStore, userSvc, authSvc)
	server.assistant.SetCatalog(catalogue)
	if querySvc != nil {
		server.assistant.SetQueryLog(querySvc)
	}
	var knowledgeOptions []knowledgeService.ServiceOption
	if syncSvc != nil {
		knowledgeOptions = append(knowledgeOptions, knowledgeService.OnConfirmed(syncSvc.SyncAsset))
	}
	knowledgeSvc := knowledgeService.NewService(knowledgeService.NewPostgresRepository(db), knowledgeOptions...)
	notesSvc := notes.New(assetSvc, knowledgeSvc, docsSvc, teamSvc).WithSuggestions(config.Knowledge.Suggestions.Enabled, config.Knowledge.Suggestions.ConfirmDays)
	server.knowledgeUpkeep = knowledgeService.NewUpkeep(knowledgeSvc, db)
	assetSvc.AddChangeObserver(server.knowledgeUpkeep)
	server.knowledgeUpkeep.Start(context.Background())
	healthAccess := coreHealth.Access{Sight: sight.ByPermission(userSvc), Roles: userSvc, Watched: links.Watched}
	agentDeps := tasks.Deps{
		DB: db, Models: server.modelConnections, Queries: querySvc, Catalog: assetSvc, SourceSettings: queryAPI.NewSourceSettings(scheduleSvc), Knowledge: knowledgeSvc, Docs: docsSvc, SourceTexts: sourceTexts, PipelineRuns: runsSvc,
		Access: agentAccess, ServiceAccounts: serviceAccountSvc, Pipelines: scheduleSvc, Secrets: scheduleEncryptor,
		Reporter: agentReporter, Mirror: tasks.NewAssetMirror(assetSvc),
	}
	if syncSvc != nil {
		agentDeps.Search = syncSvc
	}
	agentDeps.Health = coreHealth.NewStore(db, healthAccess, true)
	server.agents = newAgents(config, agentDeps, server.actions, localRunner.runner, serveHub)
	coreManifest, err := install.CoreManifest()
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to read the core plugins")
	}
	suggestSvc := suggest.NewService(db, coreManifest, suggest.Here{Databases: []string{
		net.JoinHostPort(config.Database.Host, strconv.Itoa(config.Database.Port)),
		net.JoinHostPort(cmp.Or(config.Database.DirectHost, config.Database.Host), strconv.Itoa(cmp.Or(config.Database.DirectPort, config.Database.Port))),
	}, Contained: sysinfo.InContainer(), Names: sysinfo.MachineNames(), Database: config.Database.Name}).WithPointers(addresses)
	server.wouldHelp = background.NewSingletonTask(background.SingletonConfig{Name: "would-help", DB: db, Interval: suggest.CountEvery, InitialDelay: suggest.CountAfter, TaskFn: suggestSvc.Count})
	server.wouldHelp.Start(context.Background())
	finished := runEnds{suggestSvc}
	if server.agents != nil {
		tellAgents(server.agents, assetSvc, teamSvc, lineageSvc)
		finished = append(finished, server.agents)
	}
	if checks, ok := querySvc.(queryService.Checks); ok {
		server.tableChecks = tablefacts.NewChecker(db, checks, assetSvc, assetdetail.NewStore(db), classifier)
		server.tableChecks.Start(context.Background())
		finished = append(finished, server.tableChecks)
	}
	server.places = land.NewRefresher(db)
	server.places.Start(context.Background())
	finished = append(finished, server.places)
	places := land.NewStore(db, assetSight)
	workedOut := learned.New(db, assetSight, userSvc, measured, links, server.tableChecks).WithWanted(suggestSvc)
	runsSvc.SetFinishObserver(finished)
	// A run that failed before it could start has no plugin run whose end would tell its starter.
	scheduleSvc.SetFinishObserver(append(runEnds{toldOfRunEnd{runNotifier}}, finished...))
	server.chat = newChat(config, chatDeps{
		DB: db, Encryptor: scheduleEncryptor, Settings: settingsStore, Users: userSvc, Teams: teamSvc, Inbox: notificationSvc, Tokens: authSvc, Audience: audience,
		Assistant: server.assistant, Changes: server.actions.service, Agents: server.agents, Platforms: out.platforms,
	}, announcer, gate)
	// Once everything that hears of what a run changes is in place
	if err := scheduler.Start(context.Background()); err != nil {
		log.Error().Err(err).Msg("Failed to start scheduler")
	}
	if err := connectDocker(context.Background(), config.Docker.Endpoint, scheduleSvc, settingsStore); err != nil {
		log.Error().Err(err).Msg("Failed to add the pipeline that catalogs docker.endpoint")
	}

	schedulesHandler := schedulesAPI.NewHandler(scheduleSvc, runsSvc, userSvc, authSvc, scheduleEncryptor, config, encryptionConfigured)
	if workloadIssuer != nil {
		schedulesHandler.SetIdentityIssuer(workloadIssuer)
	}
	schedulesHandler.SetConnections(githubConnections)
	if pluginInstances != nil {
		schedulesHandler.SetQueryRunner(func() (queryService.QueryRunner, func()) {
			one := plugin.NewInstanceManager(time.Minute)
			return one, one.Stop
		})
	}
	if pluginVersions != nil {
		schedulesHandler.SetPluginInstaller(pluginVersions)
	}
	schedulesHandler.SetTools(func(ctx context.Context, id string) ([]string, error) {
		on, err := localRunner.runner.Tools().Get(ctx, id)
		if err != nil {
			return nil, err
		}
		return on.Tools, nil
	})

	authHandler := auth.NewHandler(authSvc, oauthManager, userSvc, config, oauthFositeProvider).WithMFA(totpService)

	mcpHandler := mcpAPI.NewHandler(assetSvc, glossarySvc, userSvc, teamSvc, dataProductSvc, lineageSvc, finalSearchSvc, querySvc, authSvc, config, lookupsRecorder, knowledgeSvc, docsSvc).WithNotes(notesSvc).WithSourceTexts(sourceTexts).WithSignals(assetsignal.New(db)).WithColumnWords(assetdetail.NewStore(db)).WithMeasured(measured).WithLinks(links).WithLineage(assetlinks.NewLineage(lineageSvc, links)).WithAnswers(answering).
		WithSight(func(viewer authService.Principal) tablefacts.Sees { return sight.ByMRN(db, assetSight, viewer) }).
		WithActivity(mcp.Activity{Runs: runsSvc, Schedules: scheduleSvc, Recent: recentService.NewStore(db), Metrics: metricsService}).
		WithTasks(server.agents, server.actions.service).WithLand(places).WithLearned(workedOut)
	actionsHandler := actionsAPI.NewHandler(server.actions.service, db, userSvc, authSvc, config)
	tasksHandler := tasksAPI.NewHandler(server.agents, server.actions.service, actionsHandler, userSvc, authSvc, config)
	var toolSets []assistant.ToolSet
	if server.actions.hub != nil {
		sources := actionSources{db: db, schedules: scheduleSvc}
		tools := mcp.NewActionTools(server.actions.service, sources, assetSvc)
		mcpHandler.WithActions(tools)
		toolSets = append(toolSets, assistant.ToolSet{
			Name: pluginToolSet, Tools: &pluginTools{tools: tools, broker: server.actions.service, sources: sources, changes: actionsHandler},
		})
	}
	if server.agents != nil {
		toolSets = append(toolSets, assistant.ToolSet{Name: agentToolSet, Tools: tasksHandler.AssistantTools()})
	}
	if len(toolSets) > 0 {
		server.assistant.WithTools(assistant.JoinTools(toolSets...))
	}

	modelsHandler := modelsAPI.NewHandler(server.modelConnections, userSvc, authSvc, config)
	if server.agents != nil {
		modelsHandler.WithAgents(server.agents)
	}

	var setup *userService.Setup
	if config.SetupLinks() {
		setup = userService.NewSetup(db)
	}

	server.handlers = []interface{ Routes() []common.Route }{
		health.NewHandler(),
		// Agents read the alerts, so with them turned off nothing is
		health.NewStatementsHandler(coreHealth.NewStore(db, healthAccess, server.agents != nil && server.actions.hub != nil), userSvc, authSvc, config),
		assets.NewHandler(assetSvc, assetDocsSvc, userSvc, authSvc, metricsService, runsSvc, scheduleSvc, teamSvc, assetRuleSvc, scheduleEncryptor, config, lookupsRecorder).WithDetails(assetDetails).WithMeasured(measured).WithSignals(assetsignal.New(db)).WithIdentity(db).WithSearch(searchSvc).WithLinks(links).WithSight(assetSight).WithNotices(notificationSvc),
		users.NewHandler(userSvc, authSvc, config).WithMFA(totpService).WithTeams(teamSvc).WithSetup(setup),
		authHandler,
		lineage.NewHandler(lineageSvc, userSvc, authSvc, config, lookupsRecorder).WithMeasured(measured).WithLinks(links),
		mcpHandler,
		answersAPI.NewHandler(answering, userSvc, authSvc, config),
		metricsAPI.NewHandler(metricsService, userSvc, authSvc, config),
		runs.NewHandler(runsSvc, userSvc, authSvc, scheduleSvc, config),
		glossary.NewHandler(glossarySvc, userSvc, authSvc, config, lookupsRecorder),
		dataproducts.NewHandler(dataProductSvc, userSvc, authSvc, config, lookupsRecorder),
		assetrulesAPI.NewHandler(assetRuleSvc, userSvc, authSvc, config),
		docsAPI.NewHandler(docsSvc, userSvc, authSvc, config),
		notificationsAPI.NewHandler(notificationSvc, userSvc, authSvc, config),
		subscriptionsAPI.NewHandler(subscriptionSvc, userSvc, authSvc, config),
		teams.NewHandler(teamSvc, userSvc, authSvc, config),
		webhooksAPI.NewHandler(webhookSvc, teamSvc, userSvc, authSvc, config, encryptionConfigured),
		searchAPI.NewHandler(finalSearchSvc, userSvc, authSvc, metricsService, config).WithMeasured(measured),
		schedulesHandler,
		websocket.NewHandler(wsHub, config),
		rolesAPI.NewHandler(roleSvc, userSvc, authSvc, config),
		serviceaccountsAPI.NewHandler(serviceAccountSvc, userSvc, authSvc, config),
		plugins.NewHandler(userSvc, authSvc, config).WithVersions(pluginVersions).WithCommunity(communityPlugins),
		hostidentityAPI.NewHandler(hostIdentityDetector(workloadIssuer), userSvc, authSvc, config),
		ui.NewHandler(config, encryptionConfigured).WithSetup(setup, config.Auth.Anonymous.Enabled || len(oauthManager.AllProviders()) > 0),
		adminAPI.NewHandler(reindexer, userSvc, authSvc, config).With(adminAPI.Extras{DB: db, Settings: settingsStore, OAuth: oauthManager, Teams: teamSvc, Roles: roleSvc}),
		agentsAPI.NewHandler(agentSvc, userSvc, authSvc, config),
		knowledgeAPI.NewHandler(knowledgeSvc, notesSvc, userSvc, authSvc, config),
		homeAPI.NewHandler(homeService.NewService(server.actions.service, scheduleSvc, knowledgeSvc, homeService.NewJobRuns(db, assetSight)), userSvc, authSvc, config).WithLearned(workedOut),
		recentAPI.NewHandler(recentService.NewStore(db), userSvc, authSvc, config),
		landAPI.NewHandler(places, userSvc, authSvc, config),
		suggestionsAPI.NewHandler(suggestSvc, userSvc, authSvc, config).WithSight(assetSight),
		githubconnectAPI.NewHandler(config, userSvc, authSvc, githubProviders, githubApp, encryptionKeyBytes(config)),
		oauthconnectAPI.NewHandler(config, userSvc, authSvc, communityOAuth),
		modelsHandler,
		assistantAPI.NewHandler(server.assistant, userSvc, authSvc, config),
		chatAPI.NewHandler(chatAPI.Deps{
			Service: server.chat.service, Connections: server.chat.connections, Platforms: chatPlatformViews(server.chat.platforms), Teams: teamSvc, HasKey: scheduleEncryptor != nil,
		}, userSvc, authSvc, config),
		actionsHandler,
		tasksHandler,
		pipelinetoolsAPI.NewHandler(localRunner.runner, server.actions.hub, scheduleSvc, userSvc, authSvc, config),
	}
	if querySvc != nil {
		server.pluginInstances = pluginInstances
		server.handlers = append(server.handlers, queryAPI.NewHandler(querySvc, userSvc, authSvc, config))
		catalog := sensitivity.NewLookup(assetSvc, assetdetail.NewStore(db), queryAPI.NewSourceSettings(scheduleSvc))
		first := firstquestions.NewService(querySvc, assetSvc, sensitivity.NewClassifier(catalog)).WithTold(measured)
		server.handlers = append(server.handlers, queryAPI.NewWorkspaceHandler(querySvc, queryService.NewSavedQueryStore(db), queryService.NewPostgresRepository(db), first, userSvc, authSvc, config))
		pages, err := datapage.New(datapage.Deps{
			DB: db, Encryptor: scheduleEncryptor, Queries: querySvc, Reader: pagesAPI.Reader{}, Notifier: notificationSvc,
			Classifier: sensitivity.NewClassifier(catalog), Catalog: pagesAPI.Catalog{Assets: catalog},
			Person: pagesAPI.PersonFrom(userSvc),
		})
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to set up pages")
		}
		pages.Start(context.Background())
		server.pages = pages
		server.handlers = append(server.handlers, pagesAPI.NewHandler(pages, server.assistant, userSvc, authSvc, config))
	}
	if serveHub != nil {
		server.serveHub = serveHub
		server.handlers = append(server.handlers, serveAPI.NewHandler(serveEnroller, serveKeyring, userSvc, authSvc, config))
	}
	if workloadIssuer != nil {
		server.handlers = append(server.handlers, workloadidentityAPI.NewHandler(workloadIssuer, userSvc, authSvc, config))
	}

	// Set up K8s SA token auth and operator syncer if enabled
	if config.Operator.Enabled {
		k8sValidator, err := common.NewK8sTokenValidator()
		if err != nil {
			log.Warn().Err(err).Msg("K8s token validator not available - SA token auth disabled (not running in-cluster?)")
		} else {
			common.SetK8sTokenValidator(k8sValidator)
			log.Info().
				Str("namespace", config.Operator.Namespace).
				Str("service_account", config.Operator.ServiceAccount).
				Msg("K8s ServiceAccount token auth enabled")
		}

		syncer, err := operatorSync.NewSyncer(scheduleSvc, config.Operator.Namespace)
		if err != nil {
			log.Error().Err(err).Msg("Failed to create operator syncer - operator integration disabled")
		} else {
			if pluginVersions != nil {
				syncer.SetPluginInstaller(pluginVersions)
			}
			if err := syncer.Start(context.Background()); err != nil {
				log.Error().Err(err).Msg("Failed to start operator syncer")
			} else {
				server.operatorSyncer = syncer
				schedulesHandler.SetRunCRDTrigger(syncer)
				log.Info().Msg("Operator integration enabled - syncing Run CRDs to schedules")
			}
		}
	}

	return server
}

// ModelConnections returns the language models this server connects to, for the assistant and agents to resolve a model from.
func (s *Server) ModelConnections() *modelconn.Service {
	return s.modelConnections
}

// CommunityPlugins returns the manager of the community plugins this server runs.
func (s *Server) CommunityPlugins() *communityApprovals.Manager {
	return s.communityPlugins
}

// StopRuns ends the pipeline runs this server is at. Called as soon as the server is told to stop, it leaves one that is writing the most time to finish.
func (s *Server) StopRuns() {
	if s.scheduler != nil {
		s.scheduler.Stop()
	}
}

func (s *Server) Stop() {
	// Before the assistant, so that nobody asks it anything while it stops
	if s.chat != nil {
		s.chat.stop()
	}
	if s.assistant != nil {
		s.assistant.Stop()
	}
	if s.pages != nil {
		s.pages.Stop()
	}
	// Before what they act through, so that a run under way ends as interrupted rather than as failed
	if s.agents != nil {
		s.agents.Stop()
	}
	s.knowledgeUpkeep.Stop()
	s.tableChecks.Stop()
	s.places.Stop()
	s.wouldHelp.Stop()
	if s.actions != nil {
		s.actions.stop()
	}
	if s.modelConnections != nil {
		s.modelConnections.Usage().Stop()
	}
	if s.localRunner != nil {
		s.localRunner.Stop()
	}
	if s.operatorSyncer != nil {
		s.operatorSyncer.Stop()
	}
	if s.documentWords != nil {
		s.documentWords.Stop()
	}
	if s.addressesRead != nil {
		s.addressesRead.Stop()
	}
	if s.searchRepair != nil {
		s.searchRepair.Stop()
	}
	// Before all that a run writing to the catalog tells of what it writes, and the notifications of how it ended
	s.StopRuns()
	if s.agents != nil {
		s.agents.FlushEvents()
	}
	if s.syncService != nil {
		s.syncService.Stop()
	}
	if s.esIndexer != nil {
		s.esIndexer.Close()
	}
	if s.membershipReconciler != nil {
		s.membershipReconciler.Stop()
	}
	if s.accessExpiry != nil {
		s.accessExpiry.Stop()
	}
	if s.membershipService != nil {
		s.membershipService.Stop()
	}
	if s.assetRuleReconciler != nil {
		s.assetRuleReconciler.Stop()
	}
	if s.assetRuleMembershipService != nil {
		s.assetRuleMembershipService.Stop()
	}
	if s.webhookDispatcher != nil {
		s.webhookDispatcher.Stop()
	}
	if s.notificationService != nil {
		s.notificationService.Stop()
	}
	if s.wsHub != nil {
		s.wsHub.Stop()
	}
	if s.metricsService != nil {
		s.metricsService.Stop()
	}
	if s.stopPluginVersions != nil {
		s.stopPluginVersions()
	}
	if s.pluginVersions != nil {
		s.pluginVersions.Stop()
	}
	if s.pluginInstances != nil {
		s.pluginInstances.Stop()
	}
	if s.serveHub != nil {
		s.serveHub.Stop()
	}
	s.pluginSockets.Remove()
}

// newPluginVersions sets up moving core plugins to other versions without a Marmot upgrade.
func newPluginVersions(cfg *config.Config, db *pgxpool.Pool, opts install.Options) (*pluginUpdates.Manager, error) {
	policy, err := pluginUpdates.ParsePolicy(cfg.Plugins.Updates.AutoUpdate)
	if err != nil {
		return nil, err
	}
	return pluginUpdates.New(pluginUpdates.Config{
		DB:            db,
		ListenDSN:     cfg.BuildDirectDSN(),
		Install:       opts,
		IndexEnabled:  cfg.Plugins.Updates.Enabled,
		IndexRef:      cfg.Plugins.Updates.Index,
		AutoUpdate:    policy,
		CheckInterval: time.Duration(cfg.Plugins.Updates.CheckInterval) * time.Second,
	})
}

// startServeHub starts accepting plugins that serve queries from outside Marmot. Serving was explicitly enabled, so a missing encryption key or an unusable listener stops startup rather than silently leaving served sources unreachable.
func startServeHub(cfg *config.Config, db *pgxpool.Pool, schedules *runService.ScheduleService, encryptor *crypto.Encryptor, principals pluginserve.Principals, owners pluginserve.OwnerLookup, mayRunTool func(ctx context.Context, source, tool string) error) (*pluginserve.Hub, *pluginserve.Enroller, *pluginserve.Keyring) {
	store := pluginserve.NewStore(db)
	keyCfg := serveKeyConfig(cfg)
	keyring, err := pluginserve.LoadKeyring(context.Background(), store, encryptor, keyCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to load plugin serving keys")
	}
	if keyCfg.CAKeyURI != "" && !keyring.UsesKMS() {
		log.Warn().Msg("query.serve KMS keys are configured but the serving keys in use are stored in the database; rotate the serving keys to move them to the KMS")
	}

	_, port, err := net.SplitHostPort(cfg.Query.Serve.ListenAddress)
	if err != nil {
		log.Fatal().Err(err).Str("listen_address", cfg.Query.Serve.ListenAddress).Msg("Invalid query.serve.listen_address")
	}

	hub := pluginserve.NewHub(keyring, store, owners, principals, pluginserve.HubConfig{
		ListenAddress:  cfg.Query.Serve.ListenAddress,
		ReplicaAddress: serveReplicaAddress(cfg, port),
		MayRunTool:     mayRunTool,
	})
	if err := hub.Start(); err != nil {
		log.Fatal().Err(err).Msg("Failed to start plugin serving")
	}
	return hub, pluginserve.NewEnroller(keyring, store, schedules, cfg.Query.Serve.PublicAddress, port), keyring
}

// servedRunner keeps a nil hub a nil interface, so the query service sees serving as disabled rather than calling a nil pointer.
// queryGrantors names who can give a caller query access in OSS: whoever can change a user's roles for a person, and whoever manages service accounts for a machine caller.
func queryGrantors(db *pgxpool.Pool) queryService.Grantors {
	users := accessexpiry.RoleHolders(db, "users", "manage")
	serviceAccounts := accessexpiry.RoleHolders(db, "service_accounts", "manage")
	return func(ctx context.Context, principalType string) ([]notificationService.Recipient, error) {
		if principalType == string(authService.PrincipalTypeServiceAccount) {
			return serviceAccounts(ctx)
		}
		return users(ctx)
	}
}

func servedRunner(hub *pluginserve.Hub) queryService.ServedRunner {
	if hub == nil {
		return nil
	}
	return hub
}

// AccessChecks answers whether a person may make a request to this server, without making it.
func (s *Server) AccessChecks() http.Handler {
	var routes []common.Route
	for _, handler := range s.handlers {
		routes = append(routes, handler.Routes()...)
	}
	return accessChecks(routes)
}

// accessChecks serves the same routes with the same middleware, sign-in and permission checks included, and no content in place of what each route does.
func accessChecks(routes []common.Route) http.Handler {
	handlers := map[string]http.HandlerFunc{}
	for _, route := range routes {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		for _, middleware := range slices.Backward(route.Middleware) {
			handler = middleware(handler)
		}
		handlers[route.Method+" "+strings.TrimSuffix(route.Path, "/")] = handler
	}
	mux := http.NewServeMux()
	for pattern, handler := range handlers {
		mux.HandleFunc(pattern, handler)
		mux.HandleFunc(pattern+"/{$}", handler)
	}
	return mux
}

// chatWrites are the routes a chat turn may send anything but a read to, which are the ones the assistant is allowed to ask for.
func chatWrites() []common.Route {
	_, ops, err := assistant.Operations()
	if err != nil {
		log.Error().Err(err).Msg("Could not read what the assistant may do, so nothing can be changed from chat")
		return nil
	}
	var out []common.Route
	for _, op := range ops {
		if op.Method != http.MethodGet {
			out = append(out, common.Route{Method: op.Method, Path: op.Path})
		}
	}
	return out
}

func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	var routes []common.Route
	for _, handler := range s.handlers {
		routes = append(routes, handler.Routes()...)
	}

	// The assistant acts through these same routes, so every check on them applies to it
	if s.assistant != nil {
		s.assistant.SetAPI(mux)
		s.assistant.SetAccess(accessChecks(routes))
	}

	routesByPath := make(map[string][]common.Route)
	for _, route := range routes {
		path := route.Path
		pathWithoutSlash := strings.TrimSuffix(path, "/")
		// {$} makes the trailing-slash variant exact; without it, /auth/callback/
		// becomes a subtree that conflicts with /auth/{provider}/callback/.
		pathWithSlash := pathWithoutSlash + "/{$}"

		routesByPath[pathWithoutSlash] = append(routesByPath[pathWithoutSlash], route)
		routesByPath[pathWithSlash] = append(routesByPath[pathWithSlash], route)
	}

	for path, pathRoutes := range routesByPath {
		handlers := make(map[string]http.HandlerFunc)
		for _, route := range pathRoutes {
			handler := route.Handler
			for i := len(route.Middleware) - 1; i >= 0; i-- {
				handler = route.Middleware[i](handler)
			}
			handlers[route.Method] = handler
		}

		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			if r.Method == http.MethodOptions {
				return
			}

			if handler, ok := handlers[r.Method]; ok {
				// Check if this is a websocket upgrade request
				isWebSocket := r.Header.Get("Upgrade") == "websocket"

				if isWebSocket {
					// For websocket connections, use the raw ResponseWriter
					// Wrapping breaks the upgrade process
					handler(w, r)
				} else {
					// Attribute the request to a client channel (cli, sdk-go,
					// web, mcp, …) for lookup telemetry. Handlers read it back
					// via lookups.SourceFrom(ctx).
					r = r.WithContext(lookups.WithSource(r.Context(), lookups.SourceFromRequest(r)))

					// The reference goes on the response and into any error body, so a failure someone reports can be found in the log below
					var requestID string
					r, requestID = common.WithRequestID(w, r)

					// For regular HTTP requests, use the wrapped ResponseWriter for metrics
					wrapped := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
					handler(wrapped, r)
					if wrapped.statusCode >= http.StatusInternalServerError {
						log.Warn().Str("request_id", requestID).Str("method", r.Method).Str("path", r.URL.Path).
							Int("status", wrapped.statusCode).Msg("API request failed")
					}

					duration := time.Since(start)
					metricPath := s.getMetricPath(path, r.URL.Path)
					s.metricsService.Collector().RecordHTTPRequest(r.Method, metricPath, strconv.Itoa(wrapped.statusCode))
					s.metricsService.Collector().RecordHTTPDuration(r.Method, metricPath, duration)
				}
				return
			}
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		})
	}

	// Anything under /api that matched no route above is a JSON 404 rather than
	// the SPA the static handler would serve: a client asking for an endpoint
	// that does not exist must not get HTML and a 200. Registered patterns are
	// more specific, so they still win.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// Access policies are a known endpoint this build does not implement,
		// which is not the same as a path that means nothing. A bare 404 sends
		// the caller looking for a mistyped resource id, so name the reason.
		//
		// This lives in the fallback rather than in a route of its own so that
		// a distribution serving the real endpoints shadows it for free: the
		// fallback only runs when nothing else matched.
		if strings.HasPrefix(r.URL.Path, "/api/v1/iam/") {
			common.RespondError(w, http.StatusNotImplemented,
				"Access policies are not available in this edition of Marmot. "+
					"They are part of Marmot Cloud and Marmot Enterprise: https://cloud.marmotdata.io")
			return
		}
		common.RespondError(w, http.StatusNotFound, "Not found")
	})

	registerSwagger(mux)
}

// teamMembershipAdapter adapts teamService to notification.TeamMembershipProvider
type teamMembershipAdapter struct {
	teamSvc *teamService.Service
}

func (a *teamMembershipAdapter) GetTeamMemberUserIDs(ctx context.Context, teamID string) ([]string, error) {
	members, err := a.teamSvc.ListMembers(ctx, teamID)
	if err != nil {
		return nil, err
	}
	userIDs := make([]string, len(members))
	for i, m := range members {
		userIDs[i] = m.UserID
	}
	return userIDs, nil
}

type userPreferencesAdapter struct {
	userSvc userService.Service
	db      *pgxpool.Pool
}

func (a *userPreferencesAdapter) GetNotificationPreferences(ctx context.Context, userID string) (map[string]bool, error) {
	user, err := a.userSvc.Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	return a.extractNotificationPrefs(user), nil
}

// GetNotificationPreferencesBatch reads the preferences of exactly the given users in one query, so a large fan-out still honours each recipient's choices.
func (a *userPreferencesAdapter) GetNotificationPreferencesBatch(ctx context.Context, userIDs []string) (map[string]map[string]bool, error) {
	result := make(map[string]map[string]bool, len(userIDs))
	if len(userIDs) == 0 {
		return result, nil
	}

	rows, err := a.db.Query(ctx, `SELECT id::text, COALESCE(preferences->'notifications', '{}'::jsonb) FROM users WHERE id::text = ANY($1)`, userIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		var notifPrefs map[string]interface{}
		if err := rows.Scan(&id, &notifPrefs); err != nil {
			return nil, err
		}
		prefs := make(map[string]bool, len(notifPrefs))
		for key, val := range notifPrefs {
			if boolVal, ok := val.(bool); ok {
				prefs[key] = boolVal
			}
		}
		result[id] = prefs
	}
	return result, rows.Err()
}

func (a *userPreferencesAdapter) extractNotificationPrefs(user *userService.User) map[string]bool {
	result := make(map[string]bool)
	if user == nil || user.Preferences == nil {
		return result
	}

	notifPrefs, ok := user.Preferences["notifications"].(map[string]interface{})
	if !ok {
		return result
	}

	for key, val := range notifPrefs {
		if boolVal, ok := val.(bool); ok {
			result[key] = boolVal
		}
	}
	return result
}

// runCompletionNotifier tells whoever started a run by hand when it failed or was cancelled, and when it worked after the one before had failed. A run that went as usual is no news.
type runCompletionNotifier struct {
	notificationSvc *notificationService.Service
	userSvc         userService.Service
	// failedBefore reports whether the pipeline's run before this one failed.
	failedBefore func(ctx context.Context, run *plugin.Run) (bool, error)
	// overtaken reports whether a later run had gone well by the time that this one ended.
	overtaken func(ctx context.Context, run *plugin.Run) (bool, error)
}

func (n *runCompletionNotifier) OnRunCompleted(ctx context.Context, run *plugin.Run) {
	defer fault.Caught(fault.About{"run_id": run.RunID}, "Telling of a finished run failed")
	// Skip notifications for system/synthetic users that have no DB entry
	switch run.CreatedBy {
	case "scheduler", "system", "operator", "anonymous", "query":
		return
	}

	user, err := n.recipient(ctx, run)
	if err != nil {
		log.Warn().Err(err).Str("created_by", run.CreatedBy).Str("owner", run.Owner).Msg("Failed to find user for run completion notification")
		return
	}
	if user == nil {
		return
	}

	// Build notification title and message based on status
	var title, message string
	switch run.Status {
	case plugin.StatusCompleted:
		failed, err := n.failedBefore(ctx, run)
		if err != nil {
			log.Warn().Err(err).Str("run_id", run.ID).Msg("Failed to read whether the run before failed, so nobody is told that the pipeline works again")
			return
		}
		if !failed {
			return
		}
		title = "Pipeline Works Again"
		message = fmt.Sprintf("Pipeline \"%s\" completed. Its run before this one had failed.", run.PipelineName)
	case plugin.StatusFailed:
		// A run that failed before its plugin started is no run to compare with.
		if run.ID != "" {
			if overtaken, err := n.overtaken(ctx, run); err != nil {
				log.Warn().Err(err).Str("run_id", run.ID).Msg("Failed to read whether a later run went well, so the failure is told")
			} else if overtaken {
				return
			}
		}
		title = "Pipeline Failed"
		message = fmt.Sprintf("Pipeline \"%s\" failed.", run.PipelineName)
		if run.ErrorMessage != "" {
			message = fmt.Sprintf("Pipeline \"%s\" failed: %s", run.PipelineName, run.ErrorMessage)
		}
	case plugin.StatusCancelled:
		// marmot ingest itself tells whoever ran it.
		if strings.HasPrefix(run.Owner, string(authService.PrincipalTypeUser)+":") {
			return
		}
		title = "Pipeline Cancelled"
		message = fmt.Sprintf("Pipeline \"%s\" was cancelled.", run.PipelineName)
	default:
		return
	}

	// Everything the message interpolates rides in data so the UI can rebuild the copy in the viewer's language
	data := map[string]interface{}{
		"run_id":        run.ID,
		"pipeline_name": run.PipelineName,
		"status":        string(run.Status),
		"link":          fmt.Sprintf("/runs?tab=history&run=%s", run.ID),
	}
	if run.ID == "" {
		data["link"] = "/runs"
	}
	if run.Summary != nil && run.Summary.TotalEntities > 0 {
		data["total_entities"] = run.Summary.TotalEntities
	}
	if run.Status == plugin.StatusCompleted {
		data["recovered"] = true
	}
	if run.ErrorMessage != "" {
		data["error_message"] = run.ErrorMessage
	}

	input := notificationService.CreateNotificationInput{
		Recipients: []notificationService.Recipient{{Type: notificationService.RecipientTypeUser, ID: user.ID}},
		Type:       notificationService.TypeJobComplete,
		Title:      title,
		Message:    message,
		Data:       data,
	}

	// Not queued, as the queue is dropped when the server stops, and its stop ends runs.
	if _, err := n.notificationSvc.CreateSync(ctx, input); err != nil {
		log.Warn().Err(err).Str("user_id", user.ID).Msg("Failed to send run completion notification")
	}
}

// recipient finds the user who started the run, or nil when another kind of principal did. A CLI or API run records its caller's display name in CreatedBy, so the user is found by the id in Owner ("user:<id>", with "/<zone>" after it when the run names a zone); a pipeline run records the username of whoever triggered it, or a system name the caller has already skipped.
func (n *runCompletionNotifier) recipient(ctx context.Context, run *plugin.Run) (*userService.User, error) {
	kind, rest, _ := strings.Cut(run.Owner, ":")
	switch kind {
	case string(authService.PrincipalTypeUser):
		id, _, _ := strings.Cut(rest, "/")
		return n.userSvc.Get(ctx, id)
	case "", "schedule":
		return n.userSvc.GetUserByUsername(ctx, run.CreatedBy)
	default:
		return nil, nil
	}
}

type assetChangeNotifier struct {
	notificationSvc *notificationService.Service
	teamSvc         *teamService.Service
	lineageSvc      lineageService.Service
	assetSvc        asset.Service
	subscriptionSvc *subscription.Service
}

func (n *assetChangeNotifier) OnAssetUpdated(ctx context.Context, a *asset.Asset, changeType string, changedFields []string) {
	owners, err := n.teamSvc.ListAssetOwners(ctx, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get asset owners for notification")
		return
	}

	assetName := ""
	if a.Name != nil {
		assetName = *a.Name
	}

	assetMRN := ""
	if a.MRN != nil {
		assetMRN = *a.MRN
	}

	// Notify owners and subscribers of the changed asset
	recipients := make([]notificationService.Recipient, 0, len(owners))
	seen := make(map[string]bool)
	for _, owner := range owners {
		key := owner.Type + ":" + owner.ID
		if !seen[key] {
			recipients = append(recipients, notificationService.Recipient{
				Type: owner.Type,
				ID:   owner.ID,
			})
			seen[key] = true
		}
	}

	// Also include subscribers who want this notification type
	subscriberIDs, err := n.subscriptionSvc.GetSubscribersForAsset(ctx, a.ID, changeType)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get asset subscribers")
	} else {
		for _, userID := range subscriberIDs {
			key := notificationService.RecipientTypeUser + ":" + userID
			if !seen[key] {
				recipients = append(recipients, notificationService.Recipient{
					Type: notificationService.RecipientTypeUser,
					ID:   userID,
				})
				seen[key] = true
			}
		}
	}

	if len(recipients) > 0 {
		n.notificationSvc.QueueAssetChange(a.ID, assetMRN, assetName, changeType, recipients, changedFields)
	}

	// If this is a schema change, also notify lineage neighbors' owners.
	// Dispatched to a goroutine to avoid blocking the request path.
	if changeType == notificationService.TypeSchemaChange && assetMRN != "" {
		go n.notifyLineageNeighborsOfSchemaChange(context.Background(), assetMRN, assetName) //nolint:gosec // G118: intentionally detached from request context
	}
}

func (n *assetChangeNotifier) OnAssetDeleted(ctx context.Context, a *asset.Asset) {
	owners, err := n.teamSvc.ListAssetOwners(ctx, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get asset owners for deletion notification")
		return
	}

	assetName := ""
	if a.Name != nil {
		assetName = *a.Name
	}

	assetMRN := ""
	if a.MRN != nil {
		assetMRN = *a.MRN
	}

	recipients := make([]notificationService.Recipient, 0, len(owners))
	seen := make(map[string]bool)
	for _, owner := range owners {
		key := owner.Type + ":" + owner.ID
		if !seen[key] {
			recipients = append(recipients, notificationService.Recipient{
				Type: owner.Type,
				ID:   owner.ID,
			})
			seen[key] = true
		}
	}

	// Also include subscribers who want asset_deleted notifications
	subscriberIDs, err := n.subscriptionSvc.GetSubscribersForAsset(ctx, a.ID, notificationService.TypeAssetDeleted)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get asset subscribers for deletion notification")
	} else {
		for _, userID := range subscriberIDs {
			key := notificationService.RecipientTypeUser + ":" + userID
			if !seen[key] {
				recipients = append(recipients, notificationService.Recipient{
					Type: notificationService.RecipientTypeUser,
					ID:   userID,
				})
				seen[key] = true
			}
		}
	}

	if len(recipients) > 0 {
		n.notificationSvc.QueueAssetChange(a.ID, assetMRN, assetName, notificationService.TypeAssetDeleted, recipients, nil)
	}
}

func (n *assetChangeNotifier) notifyLineageNeighborsOfSchemaChange(ctx context.Context, assetMRN, assetName string) {
	defer fault.Caught(fault.About{"asset_mrn": assetMRN}, "Notifying the neighbours of a changed asset failed")
	// Notify downstream asset owners (they have an upstream schema change)
	downstreamMRNs, err := n.lineageSvc.GetImmediateNeighbors(ctx, assetMRN, "downstream")
	if err != nil {
		log.Warn().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to get downstream neighbors for upstream schema notification")
	} else {
		for _, downMRN := range downstreamMRNs {
			n.notifyNeighborOwners(ctx, downMRN, assetMRN, assetName, notificationService.TypeUpstreamSchemaChange)
		}
	}

	// Notify upstream asset owners (they have a downstream schema change)
	upstreamMRNs, err := n.lineageSvc.GetImmediateNeighbors(ctx, assetMRN, "upstream")
	if err != nil {
		log.Warn().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to get upstream neighbors for downstream schema notification")
	} else {
		for _, upMRN := range upstreamMRNs {
			n.notifyNeighborOwners(ctx, upMRN, assetMRN, assetName, notificationService.TypeDownstreamSchemaChange)
		}
	}
}

func (n *assetChangeNotifier) notifyNeighborOwners(ctx context.Context, neighborMRN, changedAssetMRN, changedAssetName, notifType string) {
	neighborAsset, err := n.assetSvc.GetByMRN(ctx, neighborMRN)
	if err != nil {
		log.Warn().Err(err).Str("mrn", neighborMRN).Msg("Failed to get neighbor asset for lineage schema notification")
		return
	}

	owners, err := n.teamSvc.ListAssetOwners(ctx, neighborAsset.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", neighborAsset.ID).Msg("Failed to get neighbor asset owners")
		return
	}

	recipients := make([]notificationService.Recipient, 0, len(owners))
	seen := make(map[string]bool)
	for _, owner := range owners {
		key := owner.Type + ":" + owner.ID
		if !seen[key] {
			recipients = append(recipients, notificationService.Recipient{
				Type: owner.Type,
				ID:   owner.ID,
			})
			seen[key] = true
		}
	}

	// Also include subscribers of the neighbor asset who want this notification type
	subscriberIDs, subErr := n.subscriptionSvc.GetSubscribersForAsset(ctx, neighborAsset.ID, notifType)
	if subErr != nil {
		log.Warn().Err(subErr).Str("asset_id", neighborAsset.ID).Msg("Failed to get neighbor asset subscribers")
	} else {
		for _, userID := range subscriberIDs {
			key := notificationService.RecipientTypeUser + ":" + userID
			if !seen[key] {
				recipients = append(recipients, notificationService.Recipient{
					Type: notificationService.RecipientTypeUser,
					ID:   userID,
				})
				seen[key] = true
			}
		}
	}

	if len(recipients) == 0 {
		return
	}

	// Use the changed asset's MRN and name for the notification content
	// The aggregator will format the appropriate title/message based on notifType
	n.notificationSvc.QueueAssetChange(neighborAsset.ID, changedAssetMRN, changedAssetName, notifType, recipients, nil)
}

type lineageChangeNotifier struct {
	notificationSvc *notificationService.Service
	teamSvc         *teamService.Service
	assetSvc        asset.Service
	subscriptionSvc *subscription.Service
}

func (n *lineageChangeNotifier) OnEdgeCreated(ctx context.Context, sourceMRN, targetMRN, edgeType string) {
	n.notifyLineageChange(ctx, sourceMRN, targetMRN)
}

func (n *lineageChangeNotifier) OnEdgeDeleted(ctx context.Context, sourceMRN, targetMRN string) {
	n.notifyLineageChange(ctx, sourceMRN, targetMRN)
}

func (n *lineageChangeNotifier) notifyLineageChange(ctx context.Context, sourceMRN, targetMRN string) {
	sourceAsset, err := n.assetSvc.GetByMRN(ctx, sourceMRN)
	if err != nil {
		log.Warn().Err(err).Str("mrn", sourceMRN).Msg("Failed to get source asset for lineage notification")
		return
	}
	targetAsset, err := n.assetSvc.GetByMRN(ctx, targetMRN)
	if err != nil {
		log.Warn().Err(err).Str("mrn", targetMRN).Msg("Failed to get target asset for lineage notification")
		return
	}

	// Queue source asset through the aggregator
	n.queueLineageChangeForAsset(ctx, sourceAsset)

	// Queue target asset through the aggregator
	n.queueLineageChangeForAsset(ctx, targetAsset)
}

func (n *lineageChangeNotifier) queueLineageChangeForAsset(ctx context.Context, a *asset.Asset) {
	owners, err := n.teamSvc.ListAssetOwners(ctx, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get asset owners for lineage notification")
	}

	recipients := make([]notificationService.Recipient, 0, len(owners))
	seen := make(map[string]bool)
	for _, owner := range owners {
		key := owner.Type + ":" + owner.ID
		if !seen[key] {
			recipients = append(recipients, notificationService.Recipient{Type: owner.Type, ID: owner.ID})
			seen[key] = true
		}
	}

	subscriberIDs, err := n.subscriptionSvc.GetSubscribersForAsset(ctx, a.ID, "lineage_change")
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get asset subscribers for lineage notification")
	}
	for _, userID := range subscriberIDs {
		key := notificationService.RecipientTypeUser + ":" + userID
		if !seen[key] {
			recipients = append(recipients, notificationService.Recipient{
				Type: notificationService.RecipientTypeUser,
				ID:   userID,
			})
			seen[key] = true
		}
	}

	if len(recipients) == 0 {
		return
	}

	assetName := ""
	if a.Name != nil {
		assetName = *a.Name
	}
	assetMRN := ""
	if a.MRN != nil {
		assetMRN = *a.MRN
	}

	n.notificationSvc.QueueAssetChange(a.ID, assetMRN, assetName, notificationService.TypeLineageChange, recipients, nil)
}

type teamMembershipNotifier struct {
	notificationSvc *notificationService.Service
}

func (n *teamMembershipNotifier) OnMemberAdded(ctx context.Context, teamID, teamName, userID, role string) {
	input := notificationService.CreateNotificationInput{
		Recipients: []notificationService.Recipient{{Type: notificationService.RecipientTypeUser, ID: userID}},
		Type:       notificationService.TypeTeamInvite,
		Title:      "Added to Team",
		Message:    fmt.Sprintf("You have been added to team \"%s\" as %s.", teamName, role),
		Data: map[string]interface{}{
			"team_id":   teamID,
			"team_name": teamName,
			"role":      role,
			"link":      fmt.Sprintf("/teams/%s", teamID),
		},
	}

	if err := n.notificationSvc.Create(ctx, input); err != nil {
		log.Warn().Err(err).Str("user_id", userID).Str("team_id", teamID).Msg("Failed to send team membership notification")
	}
}

type docsMentionNotifier struct {
	notificationSvc *notificationService.Service
	userSvc         userService.Service
	teamSvc         *teamService.Service
}

func (n *docsMentionNotifier) OnMention(ctx context.Context, mention docsService.Mention, pageID, pageTitle, entityType, entityID, mentionerID, mentionerName string) {
	log.Debug().
		Str("mention_label", mention.Label).
		Str("mention_type", mention.Type).
		Str("mention_id", mention.ID).
		Str("page_id", pageID).
		Str("mentioner_id", mentionerID).
		Msg("Processing mention notification")

	var link string
	switch entityType {
	case "asset":
		link = fmt.Sprintf("%s?page=%s&tab=documentation", asset.DiscoverPath(entityID), pageID)
	case "data_product":
		link = fmt.Sprintf("/products/%s?page=%s&tab=documentation", entityID, pageID)
	default:
		link = fmt.Sprintf("/docs/pages/%s", pageID)
	}

	// Handle based on mention type
	if mention.Type == "team" {
		n.handleTeamMention(ctx, mention, pageID, pageTitle, entityType, entityID, mentionerName, link)
	} else {
		n.handleUserMention(ctx, mention, pageID, pageTitle, entityType, entityID, mentionerID, mentionerName, link)
	}
}

func (n *docsMentionNotifier) handleUserMention(ctx context.Context, mention docsService.Mention, pageID, pageTitle, entityType, entityID, mentionerID, mentionerName, link string) {
	var mentionedUser *userService.User

	// If we have an ID, try to get user directly
	if mention.ID != "" {
		if user, err := n.userSvc.Get(ctx, mention.ID); err == nil {
			mentionedUser = user
			log.Debug().Str("mention_label", mention.Label).Str("user_id", user.ID).Msg("Found user by ID")
		}
	}

	// Fall back to searching by username/name
	if mentionedUser == nil {
		if user, err := n.userSvc.GetUserByUsername(ctx, mention.Label); err == nil {
			mentionedUser = user
			log.Debug().Str("mention_label", mention.Label).Str("user_id", user.ID).Msg("Found user by username")
		} else {
			// Search by name
			active := true
			users, _, err := n.userSvc.List(ctx, userService.Filter{
				Query:  mention.Label,
				Active: &active,
				Limit:  10,
			})
			if err == nil {
				for _, u := range users {
					if u.Name == mention.Label {
						mentionedUser = u
						log.Debug().Str("mention_label", mention.Label).Str("user_id", u.ID).Msg("Found user by name")
						break
					}
				}
			}
		}
	}

	if mentionedUser == nil {
		log.Debug().Str("mention_label", mention.Label).Msg("No user found for mention")
		return
	}

	if mentionedUser.ID == mentionerID {
		log.Debug().Str("mention_label", mention.Label).Msg("Skipping self-mention")
		return
	}

	input := notificationService.CreateNotificationInput{
		Recipients: []notificationService.Recipient{{Type: notificationService.RecipientTypeUser, ID: mentionedUser.ID}},
		Type:       notificationService.TypeMention,
		Title:      "Mentioned in Documentation",
		Message:    fmt.Sprintf("%s mentioned you in \"%s\".", mentionerName, pageTitle),
		Data: map[string]interface{}{
			"page_id":     pageID,
			"page_title":  pageTitle,
			"entity_type": entityType,
			"entity_id":   entityID,
			"mentioner":   mentionerName,
			// Distinguishes user and team mentions so the UI can rebuild the copy from type and data
			"mention_target": "user",
			"link":           link,
		},
	}

	if err := n.notificationSvc.Create(ctx, input); err != nil {
		log.Warn().Err(err).Str("user_id", mentionedUser.ID).Msg("Failed to send mention notification")
	} else {
		log.Info().Str("user_id", mentionedUser.ID).Str("page_id", pageID).Msg("Sent mention notification")
	}
}

func (n *docsMentionNotifier) handleTeamMention(ctx context.Context, mention docsService.Mention, pageID, pageTitle, entityType, entityID, mentionerName, link string) {
	var team *teamService.Team

	// If we have an ID, try to get team directly
	if mention.ID != "" {
		if t, err := n.teamSvc.GetTeam(ctx, mention.ID); err == nil {
			team = t
			log.Debug().Str("mention_label", mention.Label).Str("team_id", t.ID).Msg("Found team by ID")
		}
	}

	// Fall back to searching by name
	if team == nil {
		if t, err := n.teamSvc.GetTeamByName(ctx, mention.Label); err == nil {
			team = t
			log.Debug().Str("mention_label", mention.Label).Str("team_id", t.ID).Msg("Found team by name")
		}
	}

	if team == nil {
		log.Debug().Str("mention_label", mention.Label).Msg("No team found for mention")
		return
	}

	input := notificationService.CreateNotificationInput{
		Recipients: []notificationService.Recipient{{Type: notificationService.RecipientTypeTeam, ID: team.ID}},
		Type:       notificationService.TypeMention,
		Title:      "Team Mentioned in Documentation",
		Message:    fmt.Sprintf("%s mentioned your team in \"%s\".", mentionerName, pageTitle),
		Data: map[string]interface{}{
			"page_id":     pageID,
			"page_title":  pageTitle,
			"entity_type": entityType,
			"entity_id":   entityID,
			"mentioner":   mentionerName,
			// Distinguishes user and team mentions so the UI can rebuild the copy from type and data
			"mention_target": "team",
			"link":           link,
		},
	}

	if err := n.notificationSvc.Create(ctx, input); err != nil {
		log.Warn().Err(err).Str("team_id", team.ID).Msg("Failed to send team mention notification")
	} else {
		log.Info().Str("team_id", team.ID).Str("page_id", pageID).Msg("Sent team mention notification")
	}
}

// docsSearchSyncAdapter adapts IndexSyncService to docs.SearchObserver.
type docsSearchSyncAdapter struct {
	*searchService.IndexSyncService
}

func (a docsSearchSyncAdapter) OnDocChanged(ctx context.Context, entityType docsService.EntityType, entityID string) {
	a.OnEntityChanged(ctx, string(entityType), entityID)
}

type responseWriter struct {
	http.ResponseWriter
	statusCode int
	written    bool
}

func (rw *responseWriter) WriteHeader(code int) {
	if !rw.written {
		rw.statusCode = code
		rw.written = true
	}
	rw.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController flush streamed answers through the wrapper.
func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.written {
		rw.written = true
	}
	return rw.ResponseWriter.Write(b)
}

func (s *Server) getMetricPath(routePath, actualPath string) string {
	if strings.Contains(routePath, "{") {
		return routePath
	}
	return actualPath
}

// newGitHubConnect sets up Connect to GitHub through a GitHub App the instance's administrators set up in Settings. Without an encryption key there is nowhere safe to keep the App's key, so only access tokens are offered.
func newGitHubConnect(cfg *config.Config, store settingsService.Store, encryptor *crypto.Encryptor) (*githubapp.Service, *githubconnect.Providers) {
	app := githubapp.New(store, encryptor, encryptionKeyBytes(cfg))
	if app == nil {
		return nil, &githubconnect.Providers{}
	}
	return app, &githubconnect.Providers{App: app}
}

// encryptionKeyBytes is the decoded encryption key, nil without a valid one.
func encryptionKeyBytes(cfg *config.Config) []byte {
	if cfg.Server.EncryptionKey == "" {
		return nil
	}
	key, err := crypto.DecodeKey(cfg.Server.EncryptionKey)
	if err != nil {
		return nil
	}
	return key
}
