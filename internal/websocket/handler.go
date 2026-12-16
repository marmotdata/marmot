package websocket

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/centrifugal/centrifuge"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

// Handler handles websocket connections using Centrifuge
type Handler struct {
	hub       *Hub
	config    *config.Config
	wsHandler http.Handler
}

// NewHandler creates a new websocket handler
func NewHandler(hub *Hub, config *config.Config) *Handler {
	h := &Handler{
		hub:    hub,
		config: config,
	}

	// Create websocket handler once with proper origin checking
	h.wsHandler = centrifuge.NewWebsocketHandler(hub.Node(), centrifuge.WebsocketConfig{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			return originAllowed(r, config.Server.RootURL, isProduction())
		},
	})

	return h
}

// originAllowed decides whether a browser page at the request's Origin may open the websocket. Origins are compared as parsed scheme, host and port, never as string prefixes, so a host that merely starts with the expected one is refused.
func originAllowed(r *http.Request, rootURL string, production bool) bool {
	origin := r.Header.Get("Origin")
	got, ok := parseOrigin(origin)

	if rootURL != "" {
		want, wantOK := parseRootURL(rootURL)
		allowed := ok && wantOK && got == want
		log.Debug().
			Str("origin", origin).
			Str("root_url", rootURL).
			Bool("allowed", allowed).
			Bool("production", production).
			Msg("Websocket origin check (using root_url)")
		return allowed
	}

	if production {
		// The browser addressed this request to its Host, so a page on another site cannot make the two agree unless its own name resolves to this server; that DNS rebinding case is only closed by setting root_url, and it would equally give such a page the REST API. The scheme comes from the TLS state or a proxy's X-Forwarded-Proto.
		proto := "http"
		if r.TLS != nil {
			proto = "https"
		}
		if fwd, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ","); strings.TrimSpace(fwd) != "" {
			proto = strings.ToLower(strings.TrimSpace(fwd))
		}
		want, wantOK := parseOrigin(proto + "://" + r.Host)
		allowed := ok && wantOK && got == want
		log.Debug().
			Str("origin", origin).
			Str("host", r.Host).
			Str("x_forwarded_proto", r.Header.Get("X-Forwarded-Proto")).
			Bool("allowed", allowed).
			Msg("Websocket origin check (production, using request host)")
		return allowed
	}

	isLocalhost := ok && (got.host == "localhost" || got.host == "127.0.0.1")
	log.Debug().
		Str("origin", origin).
		Bool("is_localhost", isLocalhost).
		Msg("Websocket origin check (development, localhost only)")
	return isLocalhost
}

// webOrigin is a parsed origin with a lower-case scheme and host and its port always spelled out.
type webOrigin struct {
	scheme, host, port string
}

// parseOrigin parses an Origin header value, which is only a scheme, host and optional port. Anything else, including the opaque "null", credentials, a path or a host ending in a dot, is refused.
func parseOrigin(s string) (webOrigin, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return webOrigin{}, false
	}
	return normaliseOrigin(u)
}

// parseRootURL parses the configured root URL, ignoring any path under which Marmot is served since an Origin never carries one.
func parseRootURL(s string) (webOrigin, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil {
		return webOrigin{}, false
	}
	return normaliseOrigin(u)
}

func normaliseOrigin(u *url.URL) (webOrigin, bool) {
	o := webOrigin{scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Hostname()), port: u.Port()}
	if o.host == "" || strings.HasSuffix(o.host, ".") {
		return webOrigin{}, false
	}
	switch o.scheme {
	case "http":
		if o.port == "" {
			o.port = "80"
		}
	case "https":
		if o.port == "" {
			o.port = "443"
		}
	default:
		return webOrigin{}, false
	}
	return o, true
}

// Routes returns the websocket routes
func (h *Handler) Routes() []common.Route {
	return []common.Route{
		{
			Path:   "/api/v1/ingestion/ws",
			Method: http.MethodGet,
			Handler: func(w http.ResponseWriter, r *http.Request) {
				defer func() {
					if rec := recover(); rec != nil {
						log.Error().Interface("panic", rec).Msg("Websocket handler panic")
						http.Error(w, "Internal Server Error", http.StatusInternalServerError)
					}
				}()

				log.Debug().
					Str("path", r.URL.Path).
					Str("method", r.Method).
					Str("origin", r.Header.Get("Origin")).
					Str("upgrade", r.Header.Get("Upgrade")).
					Msg("Websocket connection request")

				h.wsHandler.ServeHTTP(w, r)
			},
			Middleware: nil,
		},
	}
}
