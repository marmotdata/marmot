package dockerproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"
)

// maxCalls bounds the calls in progress, and with them the memory that answers take.
const maxCalls = 16

// maxHeld is enough for a few pipelines that watch, each of which holds one call all the time, and for a second Marmot that is starting up.
const maxHeld = 8

// Config is all the filter can be told.
type Config struct {
	Listen       string
	AllAddresses bool
	Socket       string
	Level        Level
	Log          zerolog.Logger
}

// Serve runs the filter until ctx ends.
func Serve(ctx context.Context, cfg Config) error {
	if passes[cfg.Level] == nil {
		return fmt.Errorf("the level is %q, and it can be %q, %q or %q", cfg.Level, LevelCatalog, LevelRead, LevelLifecycle)
	}
	listener, err := listen(cfg)
	if err != nil {
		return err
	}
	server := newServer(cfg)
	// Unguarded: it only closes the server
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	cfg.Log.Info().Stringer("address", listener.Addr()).Str("level", string(cfg.Level)).Str("socket", cfg.Socket).Msg("Docker proxy is listening")
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func newServer(cfg Config) *http.Server {
	return &http.Server{
		Handler:           newProxy(cfg),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
		// Without this the server answers "OPTIONS *" itself.
		DisableGeneralOptionsHandler: true,
	}
}

func listen(cfg Config) (net.Listener, error) {
	path, ok := strings.CutPrefix(cfg.Listen, "unix://")
	if !ok {
		addr, err := listenAddress(cfg.Listen, cfg.AllAddresses)
		if err != nil {
			return nil, err
		}
		return net.ListenTCP("tcp", addr)
	}
	// The same file can have two paths, as /run and /var/run are often one folder.
	there, err := os.Stat(path)
	docker, dockerErr := os.Stat(cfg.Socket)
	if path == cfg.Socket || err == nil && dockerErr == nil && os.SameFile(there, docker) {
		return nil, fmt.Errorf("%s is Docker's own socket: listen on another path", path)
	}
	if err == nil && there.Mode()&os.ModeSocket != 0 {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			_ = conn.Close()
		}
		// Only a refusal means that nobody listens any more, as on the socket that a killed filter leaves behind.
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("something already listens on %s", path)
		}
		_ = os.Remove(path)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Only the user the filter runs as, which is Marmot's in its image.
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

// listenAddress looks the name up once, so that the address checked is the address used.
func listenAddress(listen string, all bool) (*net.TCPAddr, error) {
	addr, err := net.ResolveTCPAddr("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("cannot listen on %q: %w", listen, err)
	}
	if (addr.IP == nil || addr.IP.IsUnspecified()) && !all {
		return nil, fmt.Errorf("%q is every address of this machine, and whoever reaches the filter can read about every container: name one address, or add --all-addresses if you mean it", listen)
	}
	return addr, nil
}

type proxy struct {
	level  Level
	log    zerolog.Logger
	docker http.RoundTripper
	calls  chan struct{}
	held   chan struct{}
}

func newProxy(cfg Config) *proxy {
	return &proxy{
		level: cfg.Level,
		log:   cfg.Log,
		calls: make(chan struct{}, maxCalls),
		held:  make(chan struct{}, maxHeld),
		docker: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", cfg.Socket)
			},
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 64 << 10,
		},
	}
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	rt, target, err := match(p.level, r.Method, r.RequestURI)
	if err == nil {
		err = plain(r)
	}
	if err != nil {
		if p.level == LevelCatalog {
			// The plugin says from this why there are no logs.
			w.Header().Set("Marmot-Level", string(LevelCatalog))
		}
		p.refuse(w, r, http.StatusForbidden, err)
		return
	}
	slots := p.calls
	if rt.held {
		slots = p.held
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		if rt.held {
			// The plugin tells a person this number, and reads no text of ours.
			w.Header().Set("Marmot-Watchers", strconv.Itoa(maxHeld))
		}
		p.refuse(w, r, http.StatusServiceUnavailable, errors.New("too many calls at once"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), rt.limit)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(rt.limit + 10*time.Second))

	// Nothing of the caller's request goes on but the method and the address that was matched: no header, no body.
	res, err := p.docker.RoundTrip((&http.Request{Method: rt.method, URL: target, Host: "docker", Header: http.Header{}}).WithContext(ctx))
	if err != nil {
		p.log.Error().Err(err).Msg("Docker did not answer")
		p.refuse(w, r, http.StatusBadGateway, errors.New("Docker did not answer")) //nolint:staticcheck // a sentence for the caller that starts with a name
		return
	}
	defer func() { _ = res.Body.Close() }()
	if rt.method == http.MethodPost {
		p.log.Info().Str("path", target.Path).Int("status", res.StatusCode).Msg("Passed on a change")
	}
	switch {
	case res.StatusCode == http.StatusOK, res.StatusCode == http.StatusNoContent && rt.method == http.MethodPost, res.StatusCode == http.StatusNotModified && rt.method == http.MethodPost:
		err = rt.answer(p.level, w, res)
	case res.StatusCode >= 400 && res.StatusCode < 600:
		err = failure(w, res)
	default:
		err = errAnswer
	}
	if err != nil {
		p.refuse(w, r, http.StatusBadGateway, err)
	}
}

// plain refuses a request that carries anything besides its request line. A page in a browser always names its origin when it sends a POST, so refusing one keeps web pages from stopping containers.
func plain(r *http.Request) error {
	switch {
	case r.ContentLength != 0 || len(r.TransferEncoding) > 0:
		return errors.New("the request has a body")
	case r.Header.Get("Upgrade") != "" || r.Header.Get("Expect") != "":
		return errors.New("the request asks for another protocol")
	case r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "":
		return errors.New("the request comes from a web page")
	}
	return nil
}

func (p *proxy) refuse(w http.ResponseWriter, r *http.Request, status int, reason error) {
	p.log.Warn().Str("method", cut(r.Method, 20)).Str("path", cut(r.URL.Path, 200)).Str("from", r.RemoteAddr).Str("reason", reason.Error()).Msg("Refused a call")
	w.Header().Set("Connection", "close")
	_ = writeJSON(w, status, message{"marmot docker-proxy: " + reason.Error()})
}

type message struct {
	Message string `json:"message"`
}

// failure passes on the status and not Docker's text, which may repeat a container's settings.
func failure(w http.ResponseWriter, res *http.Response) error {
	return writeJSON(w, res.StatusCode, message{fmt.Sprintf("Docker answered %d %s", res.StatusCode, http.StatusText(res.StatusCode))})
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
