package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/plugin"
)

// identityIssuer is the part of workloadidentity.Issuer schedules need: what
// a system trusts to accept a pipeline's tokens, and minting them for a
// connection test.
type identityIssuer interface {
	runs.IdentityMinter
	IssuerURL() string
	JWKSURL() string
	PipelineSubject(name, id string) string
}

// SetIdentityIssuer lets schedules report the identity their tokens carry
// and connection tests sign in as the pipeline. Without it schedules carry
// no identity and a config signing in with Marmot's identity cannot be
// tested: the server cannot mint.
func (h *Handler) SetIdentityIssuer(issuer identityIssuer) {
	h.identity = issuer
}

// pipelineIdentity is what a system must trust for a pipeline of this
// plugin, name and id with this config. The audience is derived from a copy
// of the config, as a run would derive it, and left out when the config
// does not sign in with Marmot's identity or names no valid target yet.
func (h *Handler) pipelineIdentity(pluginID, name, id string, config map[string]interface{}) *runs.PipelineIdentity {
	if h.identity == nil {
		return nil
	}
	identity := &runs.PipelineIdentity{
		Issuer:  h.identity.IssuerURL(),
		JWKSURI: h.identity.JWKSURL(),
		Subject: h.identity.PipelineSubject(name, id),
	}
	if config != nil {
		if audience, err := plugin.BindIdentityAudience(pluginID, maps.Clone(config)); err == nil {
			identity.Audience = audience
		}
	}
	return identity
}

// attachIdentity fills in what a system must trust for each schedule. Every
// pipeline has an identity on a server with an issuer, whether or not its
// config signs in with it yet: trust is set up before the first run.
func (h *Handler) attachIdentity(schedules ...*runs.Schedule) {
	for _, s := range schedules {
		if s != nil {
			s.Identity = h.pipelineIdentity(s.PluginID, s.Name, s.ID, s.Config)
		}
	}
}

// withTestIdentity lets a connection test of a config that signs in with
// Marmot's identity run as the pipeline it will be, with the audience a run
// would have. It returns the field and message to report when it cannot.
func (h *Handler) withTestIdentity(ctx context.Context, testedAs *runs.Schedule, config plugin.RawPluginConfig) (context.Context, *common.ValidationError) {
	if !pluginsdk.Federated(pluginsdk.RawConfig(config)) {
		return ctx, nil
	}
	if testedAs.Name == "" {
		return ctx, &common.ValidationError{Field: "name", Message: "Name the pipeline first: it signs in as Marmot under that name"}
	}
	var minter runs.IdentityMinter
	if h.identity != nil {
		minter = h.identity
	}
	actor := ""
	if principal, ok := common.PrincipalFromContext(ctx); ok && principal != nil {
		actor = principal.AuditSubject()
	}
	tested, err := runs.WithPipelineIdentity(ctx, minter, testedAs, config, workloadidentity.OperationTest, actor)
	if err != nil {
		return ctx, &common.ValidationError{Field: "config", Message: err.Error()}
	}
	return tested, nil
}

// IdentityPreviewRequest is a pipeline as the add or edit form holds it.
// ScheduleID names a saved pipeline; Name is the name the pipeline will
// have, and without it a saved pipeline is shown under the name it has.
type IdentityPreviewRequest struct {
	PluginID   string                 `json:"plugin_id"`
	Config     map[string]interface{} `json:"config"`
	Name       string                 `json:"name,omitempty"`
	ScheduleID string                 `json:"schedule_id,omitempty"`
} // @name IdentityPreviewRequest

// @Summary Show the identity a pipeline would sign in with
// @Description What a system must trust to accept the tokens of a pipeline with these settings: Marmot's issuer, its key set URL, the pipeline's subject and the audience Marmot derives from the settings, so trust can be set up before the pipeline is saved. Never returns a token.
// @Tags ingestion
// @Accept json
// @Produce json
// @Param request body IdentityPreviewRequest true "Plugin, settings and name"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} runs.PipelineIdentity
// @Failure 400 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID postIngestionIdentity
// @Router /api/v1/ingestion/identity [post]
func (h *Handler) previewIdentity(w http.ResponseWriter, r *http.Request) {
	var req IdentityPreviewRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if _, err := plugin.GetRegistry().Get(req.PluginID); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Unknown plugin ID")
		return
	}
	if h.identity == nil {
		common.RespondError(w, http.StatusNotFound, "This server has no workload identity issuer")
		return
	}
	name, id := strings.TrimSpace(req.Name), ""
	if req.ScheduleID != "" {
		existing, err := h.service.GetSchedule(r.Context(), req.ScheduleID)
		if err != nil {
			if errors.Is(err, runs.ErrScheduleNotFound) {
				common.RespondError(w, http.StatusNotFound, "Schedule not found")
				return
			}
			log.Error().Err(err).Msg("Failed to get schedule")
			common.RespondError(w, http.StatusInternalServerError, "Failed to get schedule")
			return
		}
		id = existing.ID
		if name == "" {
			name = existing.Name
		}
	}
	common.RespondJSON(w, http.StatusOK, h.pipelineIdentity(req.PluginID, name, id, req.Config))
}

// identityRoutes are the routes that need an issuer's view of a pipeline.
func (h *Handler) identityRoutes() []common.Route {
	return []common.Route{{
		Path:    "/api/v1/ingestion/identity",
		Method:  http.MethodPost,
		Handler: h.previewIdentity,
		Middleware: []func(http.HandlerFunc) http.HandlerFunc{
			common.WithAuth(h.userSvc, h.authSvc, h.config),
			common.RequirePermission(h.userSvc, "ingestion", "manage"),
		},
	}}
}
