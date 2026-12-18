package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/sigstore"
)

// WithCommunity enables the community plugin routes. A nil manager leaves them answering that community plugins are unavailable.
func (h *Handler) WithCommunity(m *approvals.Manager) *Handler {
	h.community = m
	return h
}

// Reading what is installed and what the registry offers is open to anyone who can see pipelines, so the console can show it; approving, updating and removing a plugin needs plugins:manage, which only the admin role has by default; allowing a pipeline's plugin to reach a private endpoint or local path is part of managing pipelines.
func (h *Handler) communityRoutes() []common.Route {
	authenticated := common.WithAuth(h.userService, h.authService, h.config)
	view := []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userService, "ingestion", "view")}
	pipelines := []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userService, "ingestion", "manage")}
	admin := []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userService, "plugins", "manage")}
	return []common.Route{
		{Path: "/api/v1/plugins/community", Method: http.MethodGet, Middleware: view, Handler: h.listCommunity},
		{Path: "/api/v1/plugins/community", Method: http.MethodPost, Middleware: admin, Handler: h.approveCommunity},
		{Path: "/api/v1/plugins/community/registry", Method: http.MethodGet, Middleware: view, Handler: h.communityRegistry},
		{Path: "/api/v1/plugins/community/resolve", Method: http.MethodPost, Middleware: admin, Handler: h.resolveCommunity},
		{Path: "/api/v1/plugins/community/approved", Method: http.MethodGet, Middleware: view, Handler: h.approvedCommunity},
		{Path: "/api/v1/plugins/community/allowances", Method: http.MethodGet, Middleware: view, Handler: h.getAllowances},
		{Path: "/api/v1/plugins/community/allowances", Method: http.MethodPost, Middleware: pipelines, Handler: h.confirmAllowances},
		{Path: "/api/v1/plugins/community/allowances/revoke", Method: http.MethodPost, Middleware: pipelines, Handler: h.revokeAllowances},
		{Path: "/api/v1/plugins/community/allowances/needs", Method: http.MethodPost, Middleware: pipelines, Handler: h.allowanceNeeds},
		{Path: "/api/v1/plugins/community/{namespace}/{name}/update", Method: http.MethodPost, Middleware: admin, Handler: h.updateCommunity},
		{Path: "/api/v1/plugins/community/{namespace}/{name}/update/resolve", Method: http.MethodPost, Middleware: admin, Handler: h.resolveCommunityUpdate},
		{Path: "/api/v1/plugins/community/{namespace}/{name}", Method: http.MethodDelete, Middleware: admin, Handler: h.removeCommunity},
	}
}

// CommunityPluginsResponse lists the approved community plugins and the state of community plugins on this server.
type CommunityPluginsResponse struct {
	Status  approvals.Status   `json:"status"`
	Plugins []approvals.Record `json:"plugins"`
} // @name CommunityPluginsResponse

// CommunityRegistryResponse is the registry's listing of community plugins.
type CommunityRegistryResponse struct {
	Plugins []approvals.RegistryEntry `json:"plugins"`
	// NotAllowed lists the plugins, as namespace/name, whose latest version the operator's allowlist (plugins.community.allowlist) does not let anyone approve.
	NotAllowed []string `json:"not_allowed"`
} // @name CommunityRegistryResponse

// ResolveCommunityPluginRequest names a plugin to review: namespace/name from the registry, or an image with the GitHub repository that signs it.
type ResolveCommunityPluginRequest struct {
	Ref      string `json:"ref"`
	Identity string `json:"identity,omitempty"`
} // @name ResolveCommunityPluginRequest

// ResolveCommunityUpdateRequest names the new image of a plugin approved from its image; empty takes the registry's latest version.
type ResolveCommunityUpdateRequest struct {
	Ref string `json:"ref,omitempty"`
} // @name ResolveCommunityUpdateRequest

// CommunityAllowancesRequest adds or takes away what one pipeline's owner allows one community plugin.
type CommunityAllowancesRequest struct {
	Pipeline string `json:"pipeline"`
	PluginID string `json:"plugin_id"`
	approvals.AllowanceChange
} // @name CommunityAllowancesRequest

func (h *Handler) communityAvailable(w http.ResponseWriter) bool {
	if h.community == nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Community plugins are unavailable on this server")
		return false
	}
	return true
}

func actor(r *http.Request) string {
	if u, ok := common.GetAuthenticatedUser(r.Context()); ok {
		return u.Username
	}
	return "unknown"
}

// respondCommunityError maps the manager's errors to statuses. Its messages say what to do next; anything else is logged and answered generically.
func respondCommunityError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, approvals.ErrDisabled), errors.Is(err, approvals.ErrSandbox):
		common.RespondError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, approvals.ErrNotApproved), errors.Is(err, approvals.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, approvals.ErrChanged), errors.Is(err, approvals.ErrExists):
		common.RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, approvals.ErrNotAllowed):
		common.RespondError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, approvals.ErrInvalid), errors.Is(err, approvals.ErrBadRef), errors.Is(err, sigstore.ErrUnsigned), errors.Is(err, sigstore.ErrInvalid):
		common.RespondError(w, http.StatusBadRequest, err.Error())
	default:
		log.Error().Err(err).Msg("Community plugin request failed")
		common.RespondError(w, http.StatusBadGateway, "Could not complete the request. Check that the plugin's image and the plugin registry can be reached from the server, then try again")
	}
}

// @Summary List approved community plugins
// @Description The community plugins an administrator approved, each at its exact version, and whether this server can run community plugins: its sandbox level and platform.
// @Tags plugins
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} CommunityPluginsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID listCommunityPlugins
// @Router /api/v1/plugins/community [get]
func (h *Handler) listCommunity(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	records, err := h.community.List(r.Context())
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, CommunityPluginsResponse{Status: h.community.Status(), Plugins: records})
}

// @Summary List the community plugins in the plugin registry
// @Tags plugins
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} CommunityRegistryResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 502 {object} common.ErrorResponse
// @ID listCommunityRegistry
// @Router /api/v1/plugins/community/registry [get]
func (h *Handler) communityRegistry(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	entries, err := h.community.Listing(r.Context())
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	if entries == nil {
		entries = []approvals.RegistryEntry{}
	}
	resp := CommunityRegistryResponse{Plugins: entries, NotAllowed: []string{}}
	for _, e := range entries {
		if latest, ok := e.Latest(); ok && !h.community.AllowedByOperator(r.Context(), e.ID(), latest.Digest) {
			resp.NotAllowed = append(resp.NotAllowed, e.ID())
		}
	}
	common.RespondJSON(w, http.StatusOK, resp)
}

// @Summary Review a community plugin before approving it
// @Description Resolves a plugin, from the registry by namespace/name or from its image with the GitHub repository that signs it, and verifies its signature, without downloading or running its binary. The review says who publishes it, its exact digest and what it may do.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param request body ResolveCommunityPluginRequest true "Plugin to review"
// @Success 200 {object} approvals.Review
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID resolveCommunityPlugin
// @Router /api/v1/plugins/community/resolve [post]
func (h *Handler) resolveCommunity(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	var req ResolveCommunityPluginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ref == "" {
		common.RespondError(w, http.StatusBadRequest, "A plugin reference is required: namespace/name, or an image with its identity")
		return
	}
	if status := h.community.Status(); !status.Ready {
		common.RespondError(w, http.StatusServiceUnavailable, status.Reason)
		return
	}
	review, err := h.community.Resolve(r.Context(), req.Ref, req.Identity)
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, review)
}

// @Summary Approve a community plugin
// @Description Approves exactly the digest and permissions of the review the administrator saw. The server fetches and verifies the plugin again and refuses with 409 if anything differs, then installs it, checks the permissions its binary declares in the sandbox and registers it.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param request body approvals.ApproveRequest true "What was reviewed"
// @Success 201 {object} approvals.Record
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID approveCommunityPlugin
// @Router /api/v1/plugins/community [post]
func (h *Handler) approveCommunity(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	var req approvals.ApproveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ref == "" || req.Digest == "" {
		common.RespondError(w, http.StatusBadRequest, "The plugin reference and the digest you reviewed are required")
		return
	}
	rec, err := h.community.Approve(r.Context(), req, actor(r))
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	log.Info().Str("plugin", rec.ID).Str("version", rec.Version).Str("by", rec.ApprovedBy).Msg("Community plugin approved")
	common.RespondJSON(w, http.StatusCreated, rec)
}

// @Summary Review an update of a community plugin
// @Description Resolves the registry's latest version, or the image named, of an approved plugin, held to the repository and account IDs recorded when it was approved, and says what the new version may do that the approved one may not.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param namespace path string true "Plugin namespace"
// @Param name path string true "Plugin name"
// @Param request body ResolveCommunityUpdateRequest false "New image"
// @Success 200 {object} approvals.Review
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID resolveCommunityPluginUpdate
// @Router /api/v1/plugins/community/{namespace}/{name}/update/resolve [post]
func (h *Handler) resolveCommunityUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	var req ResolveCommunityUpdateRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			common.RespondError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	review, err := h.community.ResolveUpdate(r.Context(), r.PathValue("namespace")+"/"+r.PathValue("name"), req.Ref)
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, review)
}

// @Summary Approve an update of a community plugin
// @Description Approves exactly the digest and permissions of the update review the administrator saw. Community plugins are never updated without this.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param namespace path string true "Plugin namespace"
// @Param name path string true "Plugin name"
// @Param request body approvals.UpdateRequest true "What was reviewed"
// @Success 200 {object} approvals.Record
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @ID updateCommunityPlugin
// @Router /api/v1/plugins/community/{namespace}/{name}/update [post]
func (h *Handler) updateCommunity(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	var req approvals.UpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Digest == "" {
		common.RespondError(w, http.StatusBadRequest, "The digest you reviewed is required")
		return
	}
	rec, err := h.community.ApproveUpdate(r.Context(), r.PathValue("namespace")+"/"+r.PathValue("name"), req, actor(r))
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	log.Info().Str("plugin", rec.ID).Str("version", rec.Version).Str("by", rec.ApprovedBy).Msg("Community plugin updated")
	common.RespondJSON(w, http.StatusOK, rec)
}

// @Summary Remove a community plugin
// @Description Removes the approval and every pipeline's allowances for the plugin. Its pipelines fail until it is approved again; the assets they wrote stay until the pipelines are deleted.
// @Tags plugins
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param namespace path string true "Plugin namespace"
// @Param name path string true "Plugin name"
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID removeCommunityPlugin
// @Router /api/v1/plugins/community/{namespace}/{name} [delete]
func (h *Handler) removeCommunity(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	id := r.PathValue("namespace") + "/" + r.PathValue("name")
	if err := h.community.Remove(r.Context(), id, actor(r)); err != nil {
		respondCommunityError(w, err)
		return
	}
	log.Info().Str("plugin", id).Str("by", actor(r)).Msg("Community plugin removed")
	w.WriteHeader(http.StatusNoContent)
}

// @Summary List the community plugins runners may run
// @Description The enabled approvals, each with the identity, digest and permissions a runner such as marmot ingest verifies the plugin against before running it.
// @Tags plugins
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} approvals.Record
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID listApprovedCommunityPlugins
// @Router /api/v1/plugins/community/approved [get]
func (h *Handler) approvedCommunity(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	records, err := h.community.Approved(r.Context())
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, records)
}

// @Summary Read what a pipeline's owner allowed a community plugin
// @Tags plugins
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param pipeline query string true "Pipeline name"
// @Param plugin_id query string true "Community plugin ID, namespace/name"
// @Success 200 {object} approvals.Allowances
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID getCommunityPluginAllowances
// @Router /api/v1/plugins/community/allowances [get]
func (h *Handler) getAllowances(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	pipeline, id := r.URL.Query().Get("pipeline"), r.URL.Query().Get("plugin_id")
	if pipeline == "" || id == "" {
		common.RespondError(w, http.StatusBadRequest, "pipeline and plugin_id are required")
		return
	}
	a, err := h.community.Allowances(r.Context(), pipeline, id)
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, a)
}

// @Summary Allow a pipeline's community plugin to reach a private endpoint or a local path
// @Description Records that the pipeline's owner allows the plugin to connect to each private, local or loopback endpoint (host:port) or Unix socket (unix:/path), and to open each local path, and who allowed it. Changing the host or path in the pipeline's settings drops the allowance at its next run.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param request body CommunityAllowancesRequest true "Allowances"
// @Success 200 {object} approvals.Allowances
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID confirmCommunityPluginAllowances
// @Router /api/v1/plugins/community/allowances [post]
func (h *Handler) confirmAllowances(w http.ResponseWriter, r *http.Request) {
	h.changeAllowances(w, r, h.community.Confirm)
}

// @Summary Take allowances away from a pipeline's community plugin
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param request body CommunityAllowancesRequest true "Allowances"
// @Success 200 {object} approvals.Allowances
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID revokeCommunityPluginAllowances
// @Router /api/v1/plugins/community/allowances/revoke [post]
func (h *Handler) revokeAllowances(w http.ResponseWriter, r *http.Request) {
	h.changeAllowances(w, r, h.community.Revoke)
}

// CommunityAllowanceNeedsRequest is a pipeline's settings, saved or about to be, to check for what its owner still has to allow.
type CommunityAllowanceNeedsRequest struct {
	Pipeline string         `json:"pipeline"`
	PluginID string         `json:"plugin_id"`
	Config   map[string]any `json:"config"`
} // @name CommunityAllowanceNeedsRequest

// @Summary List what a pipeline's settings point a community plugin at that its owner has not allowed yet
// @Description The private, local or loopback endpoints, Unix sockets and local paths the settings name that the pipeline's owner has not allowed the plugin, so a form can ask once when the pipeline is saved rather than the run failing. Names are looked up to tell a private endpoint from a public one; public endpoints need nothing.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param request body CommunityAllowanceNeedsRequest true "Pipeline settings"
// @Success 200 {object} approvals.Needs
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID listCommunityPluginAllowanceNeeds
// @Router /api/v1/plugins/community/allowances/needs [post]
func (h *Handler) allowanceNeeds(w http.ResponseWriter, r *http.Request) {
	if !h.communityAvailable(w) {
		return
	}
	var req CommunityAllowanceNeedsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.Pipeline == "" || req.PluginID == "" {
		common.RespondError(w, http.StatusBadRequest, "pipeline and plugin_id are required")
		return
	}
	needs, err := h.community.Needs(r.Context(), req.Pipeline, req.PluginID, req.Config)
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, needs)
}

func (h *Handler) changeAllowances(w http.ResponseWriter, r *http.Request, change func(ctx context.Context, pipeline, id string, c approvals.AllowanceChange, actor string) (approvals.Allowances, error)) {
	if !h.communityAvailable(w) {
		return
	}
	var req CommunityAllowancesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	a, err := change(r.Context(), req.Pipeline, req.PluginID, req.AllowanceChange, actor(r))
	if err != nil {
		respondCommunityError(w, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, a)
}
