// Package oauthconnect serves one-click OAuth sign-in for community plugins: the routes where an administrator registers the OAuth app for a sign-in a plugin declares, and the routes a pipeline form uses to connect. The flow is split the way GitHub connect's is: the provider sends the popup back to the callback, which only checks the state against the flow cookie and hands the code to the form; the form then redeems it with its own credentials, where the cookie is checked again against the signed-in user, and gets back only a grant to save in the pipeline's encrypted setting.
package oauthconnect

import (
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	oc "github.com/marmotdata/marmot/internal/integrations/oauthconnect"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/staticfiles"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	// cookieName carries the sealed flow, scoped to the connect routes.
	cookieName = "marmot_oauth_connect"
	maxCodeLen = 8 << 10
	maxBody    = 16 << 10

	messageCallback = "marmot:oauth-callback"
	messageError    = "marmot:oauth-error"
	genericFailure  = "Signing in did not complete. Close this window and try again."
)

// Handler serves the routes. A nil service answers that sign-in is unavailable.
type Handler struct {
	cfg     *config.Config
	userSvc user.Service
	authSvc auth.Service
	svc     *oc.Service
}

// NewHandler returns the routes.
func NewHandler(cfg *config.Config, userSvc user.Service, authSvc auth.Service, svc *oc.Service) *Handler {
	return &Handler{cfg: cfg, userSvc: userSvc, authSvc: authSvc, svc: svc}
}

// Routes lists the routes. Seeing a plugin's sign-ins needs ingestion:view, registering or removing an OAuth app needs plugins:manage like approving the plugin does, and connecting a pipeline needs ingestion:manage like editing one does.
func (h *Handler) Routes() []common.Route {
	authenticated := common.WithAuth(h.userSvc, h.authSvc, h.cfg)
	return []common.Route{
		{
			Path: "/api/v1/plugins/community/{namespace}/{name}/sign-ins", Method: http.MethodGet, Handler: h.list,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userSvc, "ingestion", "view")},
		},
		{
			Path: "/api/v1/plugins/community/{namespace}/{name}/sign-ins/{field}/app", Method: http.MethodPut, Handler: h.setApp,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userSvc, "plugins", "manage")},
		},
		{
			Path: "/api/v1/plugins/community/{namespace}/{name}/sign-ins/{field}/app", Method: http.MethodDelete, Handler: h.deleteApp,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userSvc, "plugins", "manage")},
		},
		{
			Path: oc.BasePath + "/connect", Method: http.MethodPost, Handler: h.connect,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userSvc, "ingestion", "manage"), common.WithRateLimit(h.cfg, 30, 60)},
		},
		{
			// A navigation back from the provider, which carries no bearer token, so it is not authenticated. It only checks the state against the flow cookie and hands the code to the form; redeeming needs the user.
			Path: oc.CallbackPath, Method: http.MethodGet, Handler: h.callback,
		},
		{
			Path: oc.BasePath + "/redeem", Method: http.MethodPost, Handler: h.redeem,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{authenticated, common.RequirePermission(h.userSvc, "ingestion", "manage"), common.WithRateLimit(h.cfg, 30, 60)},
		},
	}
}

func (h *Handler) available(w http.ResponseWriter) bool {
	if h.svc == nil {
		common.RespondError(w, http.StatusServiceUnavailable, "One-click sign-in for community plugins needs an encryption key on this Marmot")
		return false
	}
	return true
}

func respondError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, approvals.ErrDisabled), errors.Is(err, approvals.ErrSandbox):
		common.RespondError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, approvals.ErrNotApproved), errors.Is(err, oc.ErrNoSignIn):
		common.RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, oc.ErrNotCovered), errors.Is(err, oc.ErrNotSetUp):
		common.RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, oc.ErrFlow):
		common.RespondError(w, http.StatusForbidden, "This sign-in was not started here, or it expired; connect again")
	case errors.Is(err, oc.ErrProvider):
		common.RespondError(w, http.StatusBadGateway, err.Error())
	default:
		log.Error().Err(err).Msg("Community plugin sign-in request failed")
		common.RespondError(w, http.StatusInternalServerError, "Could not complete the request")
	}
}

// SignInsResponse lists a plugin's one-click sign-ins and the redirect URI to register with the provider for each.
type SignInsResponse struct {
	RedirectURI string      `json:"redirect_uri"`
	SignIns     []oc.SignIn `json:"sign_ins"`
} // @name CommunityPluginSignInsResponse

// @Summary List a community plugin's one-click sign-ins
// @Description The oauth2 sign-ins the approved plugin declares, whether an administrator registered an OAuth app for each, why one cannot be used, and the redirect URI to register with the provider. Client secrets are never returned.
// @Tags plugins
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param namespace path string true "Plugin namespace"
// @Param name path string true "Plugin name"
// @Success 200 {object} SignInsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID listCommunityPluginSignIns
// @Router /api/v1/plugins/community/{namespace}/{name}/sign-ins [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	list, err := h.svc.SignIns(r.Context(), r.PathValue("namespace")+"/"+r.PathValue("name"))
	if err != nil {
		respondError(w, err)
		return
	}
	root, _ := common.PublicRootURL(r, h.cfg)
	common.RespondJSON(w, http.StatusOK, SignInsResponse{RedirectURI: root + oc.CallbackPath, SignIns: list})
}

// OAuthAppRequest is the OAuth app an administrator created at the provider. The secret is stored encrypted and never returned.
type OAuthAppRequest struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
} // @name CommunityPluginOAuthAppRequest

// @Summary Register the OAuth app for a community plugin's sign-in
// @Description Stores the client ID and secret of the OAuth app an administrator created at the provider for one oauth2 sign-in the approved plugin declares. Refused unless both of the sign-in's URLs are covered by the plugin's approved network rules. Replacing the app ends the connections made through the old one.
// @Tags plugins
// @Accept json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param namespace path string true "Plugin namespace"
// @Param name path string true "Plugin name"
// @Param field path string true "The setting the sign-in writes its token into"
// @Param body body OAuthAppRequest true "OAuth app"
// @Success 204
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID setCommunityPluginOAuthApp
// @Router /api/v1/plugins/community/{namespace}/{name}/sign-ins/{field}/app [put]
func (h *Handler) setApp(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	var req OAuthAppRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	id := r.PathValue("namespace") + "/" + r.PathValue("name")
	if err := h.svc.SetApp(r.Context(), id, r.PathValue("field"), req.ClientID, req.ClientSecret, actor(r)); err != nil {
		respondError(w, err)
		return
	}
	log.Info().Str("plugin", id).Str("field", r.PathValue("field")).Str("by", actor(r)).Msg("OAuth app registered for a community plugin's sign-in")
	w.WriteHeader(http.StatusNoContent)
}

// @Summary Remove the OAuth app of a community plugin's sign-in
// @Description Removes the app and every connection made through it, so pipelines using it must be connected again.
// @Tags plugins
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param namespace path string true "Plugin namespace"
// @Param name path string true "Plugin name"
// @Param field path string true "The setting the sign-in writes its token into"
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID deleteCommunityPluginOAuthApp
// @Router /api/v1/plugins/community/{namespace}/{name}/sign-ins/{field}/app [delete]
func (h *Handler) deleteApp(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	id := r.PathValue("namespace") + "/" + r.PathValue("name")
	if err := h.svc.DeleteApp(r.Context(), id, r.PathValue("field")); err != nil {
		respondError(w, err)
		return
	}
	log.Info().Str("plugin", id).Str("field", r.PathValue("field")).Str("by", actor(r)).Msg("OAuth app of a community plugin's sign-in removed")
	w.WriteHeader(http.StatusNoContent)
}

// ConnectRequest names the sign-in to connect.
type ConnectRequest struct {
	PluginID   string `json:"plugin_id"`
	TokenField string `json:"token_field"`
} // @name CommunityPluginConnectRequest

// ConnectResponse is the provider page to open in a popup.
type ConnectResponse struct {
	URL string `json:"url"`
} // @name CommunityPluginConnectResponse

// @Summary Start a one-click sign-in for a community plugin
// @Description Returns the provider's sign-in page for a popup and sets the cookie that binds the sign-in to this browser and user. Marmot runs the authorization code flow with PKCE and comes back to its own redirect URI.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param body body ConnectRequest true "Sign-in"
// @Success 200 {object} ConnectResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID startCommunityPluginConnect
// @Router /api/v1/integrations/oauth/connect [post]
func (h *Handler) connect(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Signing in needs a signed-in user")
		return
	}
	var req ConnectRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	root, _ := common.PublicRootURL(r, h.cfg)
	if !strings.HasPrefix(root, "https://") && !isLoopback(root) {
		common.RespondError(w, http.StatusBadRequest, "Signing in needs Marmot to be served over https")
		return
	}
	started, err := h.svc.Start(r.Context(), req.PluginID, req.TokenField, userID, root+oc.CallbackPath)
	if err != nil {
		respondError(w, err)
		return
	}
	setCookie(w, root, started.Cookie, 600)
	common.RespondJSON(w, http.StatusOK, ConnectResponse{URL: started.URL})
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	msg := map[string]string{"type": messageError, "message": genericFailure}
	q := r.URL.Query()
	code, state := q.Get("code"), q.Get("state")
	ck, err := r.Cookie(cookieName)
	switch {
	case h.svc == nil:
		log.Warn().Msg("OAuth sign-in callback reached a server that cannot sign in")
	case q.Get("error") != "":
		log.Info().Str("error", truncate(q.Get("error"))).Msg("The provider refused a community plugin sign-in")
	case err != nil || code == "" || state == "" || len(code) > maxCodeLen:
		log.Warn().Msg("OAuth sign-in callback without a code, state or flow cookie")
	case !h.svc.CheckState(ck.Value, state):
		log.Warn().Msg("Refused an OAuth sign-in callback whose state does not match")
	default:
		msg = map[string]string{"type": messageCallback, "code": code, "state": state}
	}
	writeCallbackPage(w, msg)
}

// RedeemRequest is what the callback handed the form.
type RedeemRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
} // @name CommunityPluginRedeemRequest

// @Summary Finish a one-click sign-in for a community plugin
// @Description Trades the code the provider sent back for tokens, which Marmot keeps encrypted, and returns the grant to save in the plugin's token setting. The grant is a credential: save it with the pipeline and never show it.
// @Tags plugins
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param body body RedeemRequest true "Code and state"
// @Success 200 {object} oc.Connected
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 502 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID redeemCommunityPluginConnect
// @Router /api/v1/integrations/oauth/redeem [post]
func (h *Handler) redeem(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Signing in needs a signed-in user")
		return
	}
	var req RedeemRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCodeLen+1<<10)).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	cookie := ""
	if ck, err := r.Cookie(cookieName); err == nil {
		cookie = ck.Value
	}
	// One attempt per sign-in, whatever happens next.
	root, _ := common.PublicRootURL(r, h.cfg)
	setCookie(w, root, "", -1)
	if req.Code == "" || req.State == "" || len(req.Code) > maxCodeLen {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	connected, err := h.svc.Finish(r.Context(), cookie, req.Code, req.State, userID)
	if err != nil {
		respondError(w, err)
		return
	}
	log.Info().Str("user_id", userID).Str("plugin", connected.PluginID).Str("field", connected.TokenField).Msg("Connected a community plugin's sign-in")
	common.RespondJSON(w, http.StatusOK, connected)
}

func actor(r *http.Request) string {
	if u, ok := common.GetAuthenticatedUser(r.Context()); ok && u != nil {
		return u.Username
	}
	return ""
}

// signedInUser is the real user behind the request; synthetic users, such as anonymous access, cannot connect anything.
func signedInUser(r *http.Request) (string, bool) {
	u, ok := common.GetAuthenticatedUser(r.Context())
	if !ok || u == nil || u.ID == "" || common.IsSyntheticUser(u) {
		return "", false
	}
	return u.ID, true
}

func truncate(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// setCookie sets or, with maxAge -1, clears the flow cookie. It is Secure unless Marmot is served over plain http on the machine it is used from.
func setCookie(w http.ResponseWriter, root, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is off only for plain http on the local machine
		Name:     cookieName,
		Value:    value,
		Path:     oc.BasePath,
		MaxAge:   maxAge,
		Secure:   !strings.HasPrefix(root, "http://"),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func isLoopback(root string) bool {
	u, err := url.Parse(root)
	if err != nil || u.Scheme != "http" {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// callbackScript is constant so the page's CSP allows it by hash; what it posts comes from the data-message attribute, which html/template escapes. It drops the code from the address bar and history and posts to the opener on this origin only, and on a same-origin BroadcastChannel in case a page on the way cut the opener.
const callbackScript = `
(function() {
	var msg = {};
	try { msg = JSON.parse(document.documentElement.getAttribute("data-message") || "{}"); } catch (e) {}
	try { history.replaceState(null, "", location.pathname); } catch (e) {}
	try { if (window.opener) { window.opener.postMessage(msg, location.origin); } } catch (e) {}
	try { var ch = new BroadcastChannel("marmot-oauth-connect"); ch.postMessage(msg); ch.close(); } catch (e) {}
	window.close();
})();
`

var callbackCSP = "default-src 'none'; script-src " + staticfiles.ScriptHash([]byte(callbackScript)) + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var callbackTmpl = template.Must(template.New("callback").Parse(`<!DOCTYPE html>
<html data-message="{{.}}">
<head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Signing in</title></head>
<body>
<p>You can close this window.</p>
<script>` + callbackScript + `</script>
</body>
</html>`))

func writeCallbackPage(w http.ResponseWriter, msg map[string]string) {
	data, err := json.Marshal(msg)
	if err != nil {
		data = []byte(`{}`)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", callbackCSP)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = callbackTmpl.Execute(w, string(data))
}
