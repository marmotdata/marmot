// Package githubconnect serves "Connect to GitHub": the routes that run a provider's browser flow for a GitHub pipeline and hand the resulting grant to the pipeline form, which saves it in the plugin's encrypted connection field, and the settings that set up the instance's own GitHub App.
//
// The flow is split in two because Marmot's API authenticates with a bearer token the browser never sends on a navigation. The provider sends the popup back to the callback, which checks the state against a cookie and hands the provider's code to the form that opened it. The form then redeems the code with its own credentials, where the cookie is checked again, this time against the signed-in user. The grant only ever travels in that authenticated JSON response.
package githubconnect

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/githubapp"
	gh "github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/staticfiles"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

const (
	basePath     = "/api/v1/integrations/github"
	callbackPath = basePath + "/callback"

	// cookieName carries the state a connect started with, bound to the
	// user who started it. Scoped to basePath, so no other route sees it.
	cookieName = "marmot_github_connect"
	// stateTTL matches the broker's session lifetime.
	stateTTL = 10 * time.Minute
	// maxCodeLen bounds the broker's sealed result. It travels in a URL,
	// so it is far smaller.
	maxCodeLen = 8 << 10

	// Message types the callback posts to the window that opened it.
	messageCallback = "marmot:github-callback"
	messageError    = "marmot:github-error"

	// genericFailure is all a browser is told when connecting fails.
	genericFailure = "Connecting to GitHub did not complete. Close this window and try again."

	// stateKeyInfo derives the cookie MAC key from the encryption key, so
	// no other use of that key can produce a valid cookie.
	stateKeyInfo = "marmot github connect state v1"
)

// providers is the part of *gh.Providers the routes need.
type providers interface {
	Active(ctx context.Context) (gh.Provider, gh.Kind, error)
}

// Handler serves the GitHub connect routes.
type Handler struct {
	cfg       *config.Config
	userSvc   user.Service
	authSvc   auth.Service
	providers providers
	// app is the instance's own GitHub App, nil without an encryption key.
	app      *githubapp.Service
	stateKey []byte
	now      func() time.Time
}

// NewHandler returns the routes. With no providers, or no encryption key to sign the state cookie with, connecting is reported as unavailable and the routes that need it refuse. app may be nil, and then no App can be set up.
func NewHandler(cfg *config.Config, userSvc user.Service, authSvc auth.Service, p *gh.Providers, app *githubapp.Service, encryptionKey []byte) *Handler {
	h := &Handler{cfg: cfg, userSvc: userSvc, authSvc: authSvc, app: app, now: time.Now}
	if app != nil && userSvc != nil {
		app.AllowUser = func(ctx context.Context, userID string) (bool, error) {
			return userSvc.HasPermission(ctx, userID, "ingestion", "manage")
		}
	}
	if p != nil {
		h.providers = p
	}
	if len(encryptionKey) > 0 {
		key, err := hkdf.Key(sha256.New, encryptionKey, nil, stateKeyInfo, 32)
		if err != nil {
			log.Error().Err(err).Msg("Failed to derive the GitHub connect state key; connecting to GitHub is unavailable")
		} else {
			h.stateKey = key
		}
	}
	return h
}

// active is the provider a new connect goes through, nil when none can.
func (h *Handler) active(ctx context.Context) (gh.Provider, gh.Kind) {
	if h.providers == nil || len(h.stateKey) == 0 {
		return nil, gh.KindNone
	}
	p, kind, err := h.providers.Active(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read how pipelines connect to GitHub")
		return nil, gh.KindNone
	}
	return p, kind
}

func (h *Handler) Routes() []common.Route {
	routes := []common.Route{
		{
			Path:    basePath,
			Method:  http.MethodGet,
			Handler: h.status,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.cfg),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
		{
			Path:    basePath + "/connect",
			Method:  http.MethodPost,
			Handler: h.connect,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.cfg),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
				common.WithRateLimit(h.cfg, 30, 60),
			},
		},
		{
			// A navigation from the broker: it carries no bearer token, so
			// it is not authenticated. It only checks the state and hands
			// the code on; redeeming needs the user.
			Path:    callbackPath,
			Method:  http.MethodGet,
			Handler: h.callback,
		},
		{
			Path:    basePath + "/redeem",
			Method:  http.MethodPost,
			Handler: h.redeem,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.cfg),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
				common.WithRateLimit(h.cfg, 30, 60),
			},
		},
	}
	if h.app != nil {
		routes = append(routes, h.appRoutes()...)
	}
	return routes
}

// StatusResponse says whether and how pipelines can connect to GitHub.
type StatusResponse struct {
	Available bool `json:"available"`
	// Kind is "app" for the instance's own GitHub App or "marmot" for Marmot's, through Marmot Cloud; empty when unavailable.
	Kind string `json:"kind"`
	// CanSetUp says this server can hold a GitHub App of its own, set up in Settings.
	CanSetUp bool `json:"can_set_up"`
} // @name GitHubIntegrationStatus

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	p, kind := h.active(r.Context())
	common.RespondJSON(w, http.StatusOK, StatusResponse{Available: p != nil, Kind: string(kind), CanSetUp: h.app != nil})
}

// ConnectRequest optionally asks for write access, for tools.
type ConnectRequest struct {
	Write bool `json:"write"`
} // @name GitHubConnectRequest

// ConnectResponse is the broker page to open in a popup.
type ConnectResponse struct {
	URL string `json:"url"`
} // @name GitHubConnectResponse

func (h *Handler) connect(w http.ResponseWriter, r *http.Request) {
	provider, kind := h.active(r.Context())
	if provider == nil {
		common.RespondError(w, http.StatusNotFound, "Connecting to GitHub is not available on this server")
		return
	}
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Connecting to GitHub needs a signed-in user")
		return
	}
	var req ConnectRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
			common.RespondError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
	}

	root, _ := common.PublicRootURL(r, h.cfg)
	if !strings.HasPrefix(root, "https://") && !(kind == gh.KindApp && isLoopback(root)) {
		common.RespondError(w, http.StatusBadRequest, "Connecting to GitHub needs Marmot to be served over https")
		return
	}
	returnURL := root + callbackPath

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		log.Error().Err(err).Msg("Failed to generate GitHub connect state")
		common.RespondError(w, http.StatusInternalServerError, "Failed to start connecting to GitHub")
		return
	}
	state := base64.RawURLEncoding.EncodeToString(buf)

	url, err := provider.Session(r.Context(), returnURL, state, req.Write)
	if err != nil {
		log.Error().Err(err).Str("kind", string(kind)).Msg("Failed to start connecting to GitHub")
		common.RespondError(w, http.StatusBadGateway, "Failed to start connecting to GitHub")
		return
	}

	h.setCookie(w, root, h.sealState(stateClaims{State: state, User: userID, Expires: h.now().Add(stateTTL).Unix()}), int(stateTTL.Seconds()))
	common.RespondJSON(w, http.StatusOK, ConnectResponse{URL: url})
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	msg := map[string]string{"type": messageError, "message": genericFailure}
	q := r.URL.Query()
	code, state := q.Get("code"), q.Get("state")
	if len(h.stateKey) == 0 {
		log.Warn().Msg("GitHub connect callback reached a server that cannot connect")
	} else if code == "" || state == "" || len(code) > maxCodeLen {
		log.Warn().Msg("GitHub connect callback without a code and state")
	} else if _, err := h.checkCookie(r, state, ""); err != nil {
		log.Warn().Err(err).Msg("Refused GitHub connect callback")
	} else {
		msg = map[string]string{"type": messageCallback, "code": code, "state": state}
	}
	writeCallbackPage(w, msg)
}

// RedeemRequest is what the callback handed the form.
type RedeemRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
} // @name GitHubRedeemRequest

// RedeemResponse is the connection to save in the pipeline's config.
type RedeemResponse struct {
	// Grant is the value for the plugin's connection field. It is a
	// credential: save it with the pipeline and never show it.
	Grant             string          `json:"grant"`
	Installation      gh.Installation `json:"installation"`
	Repositories      int             `json:"repositories"`
	WriteRepositories int             `json:"write_repositories"`
} // @name GitHubRedeemResponse

func (h *Handler) redeem(w http.ResponseWriter, r *http.Request) {
	provider, _ := h.active(r.Context())
	if provider == nil {
		common.RespondError(w, http.StatusNotFound, "Connecting to GitHub is not available on this server")
		return
	}
	userID, ok := signedInUser(r)
	if !ok {
		common.RespondError(w, http.StatusForbidden, "Connecting to GitHub needs a signed-in user")
		return
	}
	var req RedeemRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCodeLen+1<<10)).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	// One attempt per connect, whatever happens next.
	root, _ := common.PublicRootURL(r, h.cfg)
	h.setCookie(w, root, "", -1)
	if req.Code == "" || req.State == "" || len(req.Code) > maxCodeLen {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if _, err := h.checkCookie(r, req.State, userID); err != nil {
		log.Warn().Err(err).Str("user_id", userID).Msg("Refused GitHub connect redemption")
		common.RespondError(w, http.StatusForbidden, "This GitHub connection was not started here, or it expired; connect again")
		return
	}
	res, err := provider.Redeem(r.Context(), req.Code)
	if err != nil {
		log.Error().Err(err).Str("user_id", userID).Msg("Failed to redeem a GitHub connect result")
		common.RespondError(w, http.StatusBadGateway, "Failed to complete connecting to GitHub; connect again")
		return
	}
	log.Info().Str("user_id", userID).Str("account", res.Installation.Account).Int("repositories", res.Repositories).Msg("Connected a GitHub installation")
	common.RespondJSON(w, http.StatusOK, RedeemResponse{
		Grant:             res.Grant,
		Installation:      res.Installation,
		Repositories:      res.Repositories,
		WriteRepositories: res.WriteRepositories,
	})
}

// signedInUser is the real user behind the request. Synthetic users, such
// as anonymous access, cannot connect anything.
func signedInUser(r *http.Request) (string, bool) {
	u, ok := common.GetAuthenticatedUser(r.Context())
	if !ok || u == nil || u.ID == "" || common.IsSyntheticUser(u) {
		return "", false
	}
	return u.ID, true
}

// stateClaims is what the cookie binds.
type stateClaims struct {
	State   string `json:"s"`
	User    string `json:"u"`
	Expires int64  `json:"e"`
}

var (
	errNoCookie      = errors.New("no connect cookie")
	errBadCookie     = errors.New("connect cookie is not valid")
	errExpired       = errors.New("connect cookie expired")
	errStateMismatch = errors.New("state does not match the connect cookie")
	errOtherUser     = errors.New("connect was started by another user")
)

// sealState signs claims with the state key: base64url(json).base64url(mac).
func (h *Handler) sealState(c stateClaims) string {
	payload, _ := json.Marshal(c)
	p := base64.RawURLEncoding.EncodeToString(payload)
	return p + "." + base64.RawURLEncoding.EncodeToString(h.mac(p))
}

func (h *Handler) mac(payload string) []byte {
	m := hmac.New(sha256.New, h.stateKey)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// checkCookie verifies the cookie's signature and age and that it carries
// state, compared in constant time. With userID set, the cookie must also
// have been issued to that user.
func (h *Handler) checkCookie(r *http.Request, state, userID string) (*stateClaims, error) {
	ck, err := r.Cookie(cookieName)
	if err != nil || ck.Value == "" {
		return nil, errNoCookie
	}
	p, sig, ok := strings.Cut(ck.Value, ".")
	if !ok {
		return nil, errBadCookie
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, h.mac(p)) {
		return nil, errBadCookie
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return nil, errBadCookie
	}
	var c stateClaims
	if err := json.Unmarshal(payload, &c); err != nil || c.State == "" || c.User == "" {
		return nil, errBadCookie
	}
	if h.now().Unix() >= c.Expires {
		return nil, errExpired
	}
	if subtle.ConstantTimeCompare([]byte(c.State), []byte(state)) != 1 {
		return nil, errStateMismatch
	}
	if userID != "" && subtle.ConstantTimeCompare([]byte(c.User), []byte(userID)) != 1 {
		return nil, errOtherUser
	}
	return &c, nil
}

// setCookie sets or, with maxAge -1, clears the state cookie. It is Secure unless Marmot is served over plain http on the machine it is used from, which only the instance's own App allows.
func (h *Handler) setCookie(w http.ResponseWriter, root, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is off only for plain http on the local machine, see above
		Name:     cookieName,
		Value:    value,
		Path:     basePath,
		MaxAge:   maxAge,
		Secure:   !strings.HasPrefix(root, "http://"),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// callbackScript is constant so the page's CSP can allow it by hash; what
// it posts comes from the data-message attribute, which html/template
// escapes, so nothing from the request can become script. It drops the
// code from the address bar and history, posts to the opener on this
// origin only, and also on a same-origin BroadcastChannel in case a page on
// the way cut the opener.
const callbackScript = `
(function() {
	var msg = {};
	try { msg = JSON.parse(document.documentElement.getAttribute("data-message") || "{}"); } catch (e) {}
	try { history.replaceState(null, "", location.pathname); } catch (e) {}
	try { if (window.opener) { window.opener.postMessage(msg, location.origin); } } catch (e) {}
	try { var ch = new BroadcastChannel("marmot-github-connect"); ch.postMessage(msg); ch.close(); } catch (e) {}
	window.close();
})();
`

var callbackCSP = "default-src 'none'; script-src " + staticfiles.ScriptHash([]byte(callbackScript)) + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var callbackTmpl = template.Must(template.New("callback").Parse(`<!DOCTYPE html>
<html data-message="{{.}}">
<head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Connecting to GitHub</title></head>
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

// isLoopback reports whether root is plain http on this machine, the one place GitHub and browsers let a sign-in come back without https.
func isLoopback(root string) bool {
	u, err := url.Parse(root)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
