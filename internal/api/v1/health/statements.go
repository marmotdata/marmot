package health

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	authService "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/health"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	defaultStatements = 50
	maxStatements     = 200
)

// Reporter tells what is known to be wrong. *health.Store is one.
type Reporter interface {
	Report(ctx context.Context, viewer authService.Principal, ask health.Ask) (*health.Report, error)
}

// StatementsHandler serves what connected sources say is wrong, which has nothing to do with whether Marmot itself is up.
type StatementsHandler struct {
	reporter    Reporter
	userService user.Service
	authService authService.Service
	config      *config.Config
}

func NewStatementsHandler(reporter Reporter, userService user.Service, authService authService.Service, cfg *config.Config) *StatementsHandler {
	return &StatementsHandler{reporter: reporter, userService: userService, authService: authService, config: cfg}
}

func (h *StatementsHandler) Routes() []common.Route {
	return []common.Route{{
		Path: "/api/v1/health-statements", Method: http.MethodGet, Handler: h.list,
		Middleware: []func(http.HandlerFunc) http.HandlerFunc{
			common.WithAuth(h.userService, h.authService, h.config),
			common.RequirePermission(h.userService, "assets", "view"),
		},
	}}
}

// list returns what sources say is wrong now
// @Summary List what is wrong now
// @Description List what connected sources say is wrong now, such as an alert that fires or a workload that is crash looping, with since when and when Marmot last read it. Only a Grafana pipeline whose tool list_alerts is switched on and a Kubernetes pipeline whose tool list_unhealthy is are read, about once a minute. The state is not_read when no source is, not_known when a source could not be read for three minutes, and nothing_reported when all were read and none says anything. An alert's name and text are only given to those who may use the tools of its pipeline, and the names of pipelines to those who may view them.
// @Tags assets
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param asset_id query string false "Only what is said of this asset"
// @Param ended query bool false "Also what is no longer said, which is kept for 8 days. That is what sources no longer report, not a promise that all is well" default(false)
// @Param limit query int false "At most this many, up to 200" default(50)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} health.Report
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID listHealthStatements
// @Router /api/v1/health-statements [get]
func (h *StatementsHandler) list(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	ask := health.Ask{AssetID: q.Get("asset_id"), Limit: defaultStatements}
	var err error
	if v := q.Get("ended"); v != "" {
		if ask.Ended, err = strconv.ParseBool(v); err != nil {
			common.RespondError(w, http.StatusBadRequest, "ended must be true or false")
			return
		}
	}
	if v := q.Get("limit"); v != "" {
		if ask.Limit, err = strconv.Atoi(v); err != nil || ask.Limit < 1 || ask.Limit > maxStatements {
			common.RespondError(w, http.StatusBadRequest, "limit must be a number from 1 to 200")
			return
		}
	}
	if v := q.Get("offset"); v != "" {
		if ask.Offset, err = strconv.Atoi(v); err != nil || ask.Offset < 0 {
			common.RespondError(w, http.StatusBadRequest, "offset must be a number from 0")
			return
		}
	}
	viewer, _ := common.PrincipalFromContext(r.Context())
	report, err := h.reporter.Report(r.Context(), viewer, ask)
	switch {
	case errors.Is(err, health.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "Asset not found")
	case err != nil:
		log.Error().Err(err).Msg("Failed to list health statements")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list what is wrong")
	default:
		common.RespondJSON(w, http.StatusOK, report)
	}
}
