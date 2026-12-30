package assets

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"slices"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/assetrule"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	assetService     asset.Service
	assetDocsService assetdocs.Service
	userService      user.Service
	authService      auth.Service
	metricsService   *metrics.Service
	runService       runs.Service
	scheduleService  *runs.ScheduleService
	teamService      *team.Service
	assetRuleService assetrule.Service
	encryptor        *crypto.Encryptor
	config           *config.Config
	lookups          lookups.Recorder
	details          *assetdetail.Store
	measured         *tablefacts.Reader
	signals          *assetsignal.Service
	db               *pgxpool.Pool
	search           search.Service
	sight            sight.Sight
	links            *assetlinks.Service
	notices          *notification.Service
}

func NewHandler(
	assetService asset.Service,
	assetDocsService assetdocs.Service,
	userService user.Service,
	authService auth.Service,
	metricsService *metrics.Service,
	runService runs.Service,
	scheduleService *runs.ScheduleService,
	teamService *team.Service,
	assetRuleService assetrule.Service,
	encryptor *crypto.Encryptor,
	config *config.Config,
	lookupsRecorder lookups.Recorder,
) *Handler {
	return &Handler{
		assetService:     assetService,
		assetDocsService: assetDocsService,
		userService:      userService,
		authService:      authService,
		metricsService:   metricsService,
		runService:       runService,
		scheduleService:  scheduleService,
		teamService:      teamService,
		assetRuleService: assetRuleService,
		encryptor:        encryptor,
		config:           config,
		lookups:          lookupsRecorder,
	}
}

// WithDetails adds field annotations and tab counts to the asset page's endpoints; without it those endpoints are not registered.
func (h *Handler) WithDetails(details *assetdetail.Store) *Handler {
	h.details = details
	return h
}

// WithSight sets which assets each reader may view. Without it whoever a route lets in may view them all.
func (h *Handler) WithSight(s sight.Sight) *Handler {
	h.sight = s
	return h
}

// WithNotices tells the owners of a table what others say of it.
func (h *Handler) WithNotices(notices *notification.Service) *Handler {
	h.notices = notices
	return h
}

// WithMeasured adds what Marmot counted in a table's columns to asset responses.
func (h *Handler) WithMeasured(measured *tablefacts.Reader) *Handler {
	h.measured = measured
	return h
}

// WithSignals adds staleness and popularity to asset responses and registers the stale assets listing; without it neither is served.
func (h *Handler) WithSignals(signals *assetsignal.Service) *Handler {
	h.signals = signals
	return h
}

// WithSearch answers searches with words from the search of everything instead of ranking every asset.
func (h *Handler) WithSearch(search search.Service) *Handler {
	h.search = search
	return h
}

func (h *Handler) Routes() []common.Route {
	view := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "assets", "view"),
	}
	manage := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "assets", "manage"),
	}
	routes := []common.Route{
		{Path: "/api/v1/assets/by-mrn", Method: http.MethodPut, Handler: h.upsertByMRN, Middleware: manage},
		{Path: "/api/v1/assets/merge/{id}", Method: http.MethodPost, Handler: h.mergeAsset, Middleware: manage},
		{Path: "/api/v1/assets/identity/{id}", Method: http.MethodGet, Handler: h.getIdentity, Middleware: view},
		{Path: "/api/v1/zone-bindings", Method: http.MethodGet, Handler: h.listZoneBindings, Middleware: view},
		{Path: "/api/v1/zone-bindings", Method: http.MethodPut, Handler: h.putZoneBinding, Middleware: manage},
		{Path: "/api/v1/zone-bindings", Method: http.MethodDelete, Handler: h.deleteZoneBinding, Middleware: manage},
		{Path: "/api/v1/mrn/resolve", Method: http.MethodGet, Handler: h.resolveMRN, Middleware: view},
		{
			Path:    "/api/v1/assets/",
			Method:  http.MethodPost,
			Handler: h.createAsset,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/{id}",
			Method:  http.MethodGet,
			Handler: h.getAsset,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/{id}",
			Method:  http.MethodPut,
			Handler: h.updateAsset,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/{id}",
			Method:  http.MethodDelete,
			Handler: h.deleteAsset,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/search",
			Method:  http.MethodGet,
			Handler: h.searchAssets,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 50, 60), // 50 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/my-assets",
			Method:  http.MethodGet,
			Handler: h.getMyAssets,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 50, 60), // 50 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/summary",
			Method:  http.MethodGet,
			Handler: h.summaryAssets,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 30, 60), // 30 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/qualified-name",
			Method:  http.MethodGet,
			Handler: h.getAssetByQualifiedNameQuery,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/documentation",
			Method:  http.MethodGet,
			Handler: h.getAssetDocumentationQuery,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/lookup",
			Method:  http.MethodGet,
			Handler: h.lookupAssetQuery,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/qualified-name/{name}",
			Method:  http.MethodGet,
			Handler: h.getAssetByMRN,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/tags/{id}",
			Method:  http.MethodPost,
			Handler: h.addTag,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/tags/{id}",
			Method:  http.MethodDelete,
			Handler: h.removeTag,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/documentation/{mrn}",
			Method:  http.MethodGet,
			Handler: h.getAssetDocumentation,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/documentation/",
			Method:  http.MethodPost,
			Handler: h.createAssetDocumentation,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/documentation/batch",
			Method:  http.MethodPost,
			Handler: h.batchCreateDocumentation,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/match-pattern/",
			Method:  http.MethodGet,
			Handler: h.matchAssetPattern,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 50, 60), // 50 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/suggestions/metadata/fields",
			Method:  http.MethodGet,
			Handler: h.getMetadataFieldSuggestions,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 50, 60), // 50 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/suggestions/metadata/values",
			Method:  http.MethodGet,
			Handler: h.getMetadataValueSuggestions,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 50, 60), // 50 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/suggestions/tags",
			Method:  http.MethodGet,
			Handler: h.getTagSuggestions,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 50, 60), // 50 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/lookup/{type}/{service}/{name}",
			Method:  http.MethodGet,
			Handler: h.lookupAsset,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/run-history/{id}",
			Method:  http.MethodGet,
			Handler: h.getRunHistory,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 30, 60), // 30 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/assets/run-history-histogram/{id}",
			Method:  http.MethodGet,
			Handler: h.getRunHistoryHistogram,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 30, 60), // 30 requests per 60 seconds
			},
		},
		// Term associations
		{
			Path:    "/api/v1/assets/terms/{id}",
			Method:  http.MethodPost,
			Handler: h.addTerms,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/terms/{id}",
			Method:  http.MethodDelete,
			Handler: h.removeTerm,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/terms/{id}",
			Method:  http.MethodGet,
			Handler: h.getAssetTerms,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/batch",
			Method:  http.MethodPost,
			Handler: h.batchGetAssets,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 100, 60),
			},
		},
		{
			Path:    "/api/v1/assets/by-glossary-term/{term_id}",
			Method:  http.MethodGet,
			Handler: h.getAssetsByTerm,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/owners/",
			Method:  http.MethodGet,
			Handler: h.listAssetOwners,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
		{
			Path:    "/api/v1/assets/owners/",
			Method:  http.MethodPost,
			Handler: h.addAssetOwner,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/assets/owners/",
			Method:  http.MethodDelete,
			Handler: h.removeAssetOwner,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
	}

	if h.details != nil {
		routes = append(routes, h.detailRoutes()...)
	}

	if h.links != nil {
		routes = append(routes,
			common.Route{Path: "/api/v1/assets/links/{id}", Method: http.MethodGet, Handler: h.getLinks, Middleware: view},
			common.Route{Path: "/api/v1/assets/links/{id}/place", Method: http.MethodPut, Handler: h.putPlace, Middleware: append(slices.Clone(view), common.RequirePermission(h.userService, "ingestion", "manage"))},
		)
	}

	if h.signals != nil {
		routes = append(routes, common.Route{
			Path:    "/api/v1/assets/stale",
			Method:  http.MethodGet,
			Handler: h.listStaleAssets,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		})
	}

	return routes
}
