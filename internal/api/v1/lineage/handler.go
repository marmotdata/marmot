package lineage

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	lineageService lineage.Service
	links          *assetlinks.Service
	userService    user.Service
	authService    auth.Service
	config         *config.Config
	lookups        lookups.Recorder
	measured       *tablefacts.Reader
}

func NewHandler(lineageService lineage.Service, userService user.Service, authService auth.Service, config *config.Config, lookupsRecorder lookups.Recorder) *Handler {
	return &Handler{
		lineageService: lineageService,
		userService:    userService,
		authService:    authService,
		config:         config,
		lookups:        lookupsRecorder,
	}
}

// WithLinks has the lineage of an asset follow the links between sources too.
func (h *Handler) WithLinks(links *assetlinks.Service) *Handler {
	h.links = links
	return h
}

// WithMeasured leaves what people turned off of tables out of what Ask Marmot reads.
func (h *Handler) WithMeasured(r *tablefacts.Reader) *Handler {
	h.measured = r
	return h
}

func (h *Handler) Routes() []common.Route {
	var openLineageMiddleware []func(http.HandlerFunc) http.HandlerFunc
	if h.config.OpenLineage.Auth.Enabled {
		openLineageMiddleware = []func(http.HandlerFunc) http.HandlerFunc{
			common.WithAuth(h.userService, h.authService, h.config),
			common.RequirePermission(h.userService, "assets", "manage"),
		}
	} else {
		openLineageMiddleware = []func(http.HandlerFunc) http.HandlerFunc{}
	}

	return []common.Route{
		{
			Path:    "/api/v1/lineage/assets/{id}",
			Method:  http.MethodGet,
			Handler: h.getAssetLineage,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 30, 60), // 30 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/lineage/direct",
			Method:  http.MethodPost,
			Handler: h.createDirectLineage,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/lineage/direct/{id}",
			Method:  http.MethodDelete,
			Handler: h.deleteDirectLineage,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		{
			Path:    "/api/v1/lineage/direct/{id}",
			Method:  http.MethodGet,
			Handler: h.getDirectLineage,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
				common.WithRateLimit(h.config, 30, 60), // 30 requests per 60 seconds
			},
		},
		{
			Path:    "/api/v1/lineage/batch",
			Method:  http.MethodPost,
			Handler: h.batchCreateLineage,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "manage"),
			},
		},
		// OpenLineage endpoint - auth configurable via openlineage.auth.enabled
		{
			Path:       "/api/v1/lineage",
			Method:     http.MethodPost,
			Handler:    h.ingestOpenLineageEvent,
			Middleware: openLineageMiddleware,
		},
	}
}
