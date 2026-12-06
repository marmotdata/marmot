package githubconnect

import (
	"encoding/json"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/integrations/githubapp"
	"github.com/rs/zerolog/log"
)

// appRoutes set up the instance's own GitHub App and serve its browser flow. Setting the App up changes how every pipeline connects, so it takes managing ingestion.
func (h *Handler) appRoutes() []common.Route {
	view := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userSvc, h.authSvc, h.cfg),
		common.RequirePermission(h.userSvc, "ingestion", "view"),
	}
	manage := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userSvc, h.authSvc, h.cfg),
		common.RequirePermission(h.userSvc, "ingestion", "manage"),
		common.WithRateLimit(h.cfg, 30, 60),
	}
	// Navigations to and from GitHub carry no bearer token; each checks the sealed state and cookie its flow started with.
	limited := []func(http.HandlerFunc) http.HandlerFunc{common.WithRateLimit(h.cfg, 60, 60)}
	return []common.Route{
		{Path: githubapp.BasePath, Method: http.MethodGet, Handler: h.getApp, Middleware: view},
		{Path: githubapp.BasePath, Method: http.MethodPut, Handler: h.putApp, Middleware: manage},
		{Path: githubapp.BasePath, Method: http.MethodDelete, Handler: h.deleteApp, Middleware: manage},
		{Path: githubapp.BasePath + "/manifest", Method: http.MethodPost, Handler: h.startManifest, Middleware: manage},
		{Path: githubapp.BasePath + "/created", Method: http.MethodGet, Handler: h.app.HandleCreated, Middleware: limited},
		{Path: githubapp.BasePath + "/connect", Method: http.MethodGet, Handler: h.app.HandleConnect, Middleware: limited},
		{Path: githubapp.BasePath + "/oauth", Method: http.MethodGet, Handler: h.app.HandleOAuth, Middleware: limited},
		{Path: githubapp.BasePath + "/setup", Method: http.MethodGet, Handler: h.app.HandleSetup, Middleware: limited},
		{Path: githubapp.BasePath + "/confirm", Method: http.MethodPost, Handler: h.app.HandleConfirm, Middleware: limited},
	}
}

func (h *Handler) getApp(w http.ResponseWriter, r *http.Request) {
	v, err := h.app.View(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the GitHub App")
		common.RespondError(w, http.StatusInternalServerError, "Failed to read the GitHub App")
		return
	}
	common.RespondJSON(w, http.StatusOK, v)
}

func (h *Handler) putApp(w http.ResponseWriter, r *http.Request) {
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Setting up a GitHub App needs a signed-in user")
		return
	}
	var in githubapp.ExistingApp
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	v, err := h.app.SaveExisting(r.Context(), in, userID)
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	common.RespondJSON(w, http.StatusOK, v)
}

func (h *Handler) deleteApp(w http.ResponseWriter, r *http.Request) {
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Removing the GitHub App needs a signed-in user")
		return
	}
	if err := h.app.Remove(r.Context(), userID); err != nil {
		log.Error().Err(err).Msg("Failed to remove the GitHub App")
		common.RespondError(w, http.StatusInternalServerError, "Failed to remove the GitHub App")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ManifestRequest names who owns the App GitHub creates.
type ManifestRequest struct {
	// Organisation owns the App; empty means the signed-in GitHub user's own account.
	Organisation string `json:"organisation"`
	// Name is the App's name on GitHub, unique across GitHub; empty picks one from Marmot's address.
	Name string `json:"name"`
} // @name GitHubAppManifestRequest

func (h *Handler) startManifest(w http.ResponseWriter, r *http.Request) {
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Setting up a GitHub App needs a signed-in user")
		return
	}
	var req ManifestRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			common.RespondError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	root, _ := common.PublicRootURL(r, h.cfg)
	start, err := h.app.StartManifest(w, root, req.Organisation, req.Name, userID)
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	common.RespondJSON(w, http.StatusOK, start)
}
