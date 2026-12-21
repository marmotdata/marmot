package plugins

import (
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/updates"
)

func (h *Handler) installRoutes() []common.Route {
	authenticated := common.WithAuth(h.userService, h.authService, h.config)
	manage := []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userService, "ingestion", "manage")}
	return []common.Route{
		{Path: "/api/v1/plugins/installs/{id}", Method: http.MethodPost, Middleware: manage, Handler: h.installPlugin},
		{Path: "/api/v1/plugins/installs/{id}", Method: http.MethodDelete, Middleware: manage, Handler: h.removePlugin},
	}
}

// @Summary Install a core plugin
// @Description Downloads the plugin by the digest this release or the signed plugin index gives, registers it and records it as installed, so every replica has it. Returns once it is installed, with its full metadata. Installing a plugin that is already installed changes nothing.
// @Tags plugins
// @Security ApiKeyAuth
// @Security BearerAuth
// @Produce json
// @Param id path string true "Plugin ID"
// @Success 200 {object} PluginInfo
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 502 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID installPlugin
// @Router /api/v1/plugins/installs/{id} [post]
func (h *Handler) installPlugin(w http.ResponseWriter, r *http.Request) {
	if h.versions == nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Installing plugins is unavailable on this server")
		return
	}
	id := r.PathValue("id")
	err := h.versions.EnsureInstalled(r.Context(), id, updates.SourceManual, username(r))
	switch {
	case err == nil:
	case errors.Is(err, updates.ErrUnknownPlugin):
		common.RespondError(w, http.StatusNotFound, "Not a core plugin")
		return
	case errors.Is(err, install.ErrNotCached):
		common.RespondError(w, http.StatusConflict, err.Error())
		return
	default:
		log.Error().Err(err).Str("plugin", id).Msg("Plugin install failed")
		common.RespondError(w, http.StatusBadGateway, "Installing the plugin failed: "+err.Error())
		return
	}
	entry, err := plugin.GetRegistry().Get(id)
	if err != nil {
		common.RespondError(w, http.StatusBadGateway, "The plugin was installed but did not load")
		return
	}
	info := summarise(entry.Meta)
	info.Origin = h.origin(id)
	common.RespondJSON(w, http.StatusOK, info)
}

// @Summary Remove a core plugin
// @Description Takes the plugin out of the installed set, so no replica downloads it again, and deletes its cached binaries. Refused while a pipeline uses it.
// @Tags plugins
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Plugin ID"
// @Success 204
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID removePlugin
// @Router /api/v1/plugins/installs/{id} [delete]
func (h *Handler) removePlugin(w http.ResponseWriter, r *http.Request) {
	if h.versions == nil {
		common.RespondError(w, http.StatusServiceUnavailable, "Installing plugins is unavailable on this server")
		return
	}
	id := r.PathValue("id")
	err := h.versions.Remove(r.Context(), id, username(r))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, updates.ErrUnknownPlugin):
		common.RespondError(w, http.StatusNotFound, "Not a core plugin")
	case errors.Is(err, updates.ErrInUse):
		common.RespondError(w, http.StatusConflict, "A pipeline uses this plugin; delete the pipelines that use it first")
	case errors.Is(err, updates.ErrLocalOverride):
		common.RespondError(w, http.StatusConflict, "This plugin is in the local plugins directory; remove it from there")
	case errors.Is(err, updates.ErrCompiledIn):
		common.RespondError(w, http.StatusConflict, "This plugin is compiled into Marmot and cannot be removed")
	default:
		log.Error().Err(err).Str("plugin", id).Msg("Plugin remove failed")
		common.RespondError(w, http.StatusInternalServerError, "Failed to remove the plugin")
	}
}

// username names the signed-in user for the record of who installed or removed a plugin.
func username(r *http.Request) string {
	if u, ok := common.GetAuthenticatedUser(r.Context()); ok {
		return u.Username
	}
	return "unknown"
}
