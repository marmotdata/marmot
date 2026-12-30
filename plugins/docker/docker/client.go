package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// oldestAPI is the oldest Engine API the plugin speaks, Docker 19.03's, and newestAPI the newest whose answers it was written against. A newer daemon is asked in newestAPI.
	oldestAPI = "1.40"
	newestAPI = "1.52"

	callTimeout = 30 * time.Second
	// maxAnswer bounds one JSON answer, so a wrong endpoint cannot fill the memory.
	maxAnswer = 64 << 20
)

// apiError is an answer from the endpoint that is not a success. It keeps the status and never Docker's message, which can quote a container's settings.
type apiError struct {
	status int
	call   string
	// level is the level of the filter that refused the call, where it lets through only what the catalog needs.
	level string
	// watchers is how many calls for events the filter holds at once, when it refused one for that.
	watchers int
}

func (e *apiError) Error() string {
	switch e.status {
	case http.StatusForbidden:
		if strings.HasPrefix(e.call, http.MethodPost) {
			return "the filter in front of Docker allows only reading. Start it with --level lifecycle"
		}
		if e.level == "catalog" && strings.HasSuffix(e.call, "/logs") {
			return "container logs are not shared with Marmot: add MARMOT_DOCKER_LEVEL=read to the .env file beside its compose.yaml, or --level read to the filter's command, and run docker compose up -d"
		}
		return fmt.Sprintf("the endpoint does not allow %s", e.call)
	case http.StatusNotFound:
		return fmt.Sprintf("%s: Docker does not know it", e.call)
	case http.StatusNotImplemented:
		return fmt.Sprintf("%s: this Docker cannot do that, as when a container's log driver keeps nothing to read", e.call)
	case http.StatusBadGateway:
		return "the filter in front of Docker got no usable answer from it. Check that Docker runs and that the filter may use its socket"
	case http.StatusServiceUnavailable:
		if e.watchers > 0 {
			return fmt.Sprintf("The Docker filter serves %d watchers at a time", e.watchers)
		}
		return fmt.Sprintf("%s: the endpoint is busy. Try again", e.call)
	}
	return fmt.Sprintf("%s: the endpoint answered %d %s", e.call, e.status, http.StatusText(e.status))
}

func isNotFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == http.StatusNotFound
}

// client speaks to the Docker Engine API. Everything is a GET but the three calls in post.
type client struct {
	http    *http.Client
	base    string
	name    string
	version versionInfo
	api     string
	// remote is the TCP address the endpoint was reached at.
	remote atomic.Pointer[net.TCPAddr]
}

type versionInfo struct {
	Version       string
	APIVersion    string `json:"ApiVersion"`
	MinAPIVersion string
	Os            string
	Arch          string
}

// connect asks the endpoint for its version and settles on an API version both sides speak.
func connect(ctx context.Context, ep *endpoint) (*client, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	c := &client{base: "http://" + ep.address, name: "tcp://" + ep.address}
	network, address := "tcp", ep.address
	if ep.tls != nil {
		c.base = "https://" + ep.address
	}
	if ep.socket != "" {
		network, address = "unix", ep.socket
		c.base, c.name = "http://docker", "unix://"+ep.socket
	}
	c.http = &http.Client{
		// Proxy stays unset: the endpoint is reached directly, whatever HTTP_PROXY says.
		Transport: &http.Transport{
			TLSClientConfig: ep.tls,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := dialer.DialContext(ctx, network, address)
				if err == nil {
					remote, _ := conn.RemoteAddr().(*net.TCPAddr)
					c.remote.CompareAndSwap(nil, remote)
				}
				return conn, err
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if err := c.get(ctx, "/version", nil, &c.version); err != nil {
		c.close()
		return nil, notDocker(err, ep.tls != nil)
	}
	api, err := agreeAPI(c.version)
	if err != nil {
		c.close()
		return nil, err
	}
	c.api = api
	return c, nil
}

var (
	errNotDocker = errors.New("what answers there is not Docker. Check the port")
	errWantsTLS  = errors.New("what answers there refuses plain text. If Docker uses TLS on this port, write https:// before the address and add the certificates in the advanced settings")
)

// notDocker says what a failed first call means, since a person sees it while setting up.
func notDocker(err error, tls bool) error {
	var e *apiError
	switch {
	case errors.Is(err, errAnswer):
		return errNotDocker
	case !errors.As(err, &e):
		return err
	case e.status == http.StatusBadRequest && !tls:
		return errWantsTLS
	case e.status < 400, e.status == http.StatusNotFound:
		return errNotDocker
	}
	return err
}

func (c *client) close() { c.http.CloseIdleConnections() }

func agreeAPI(v versionInfo) (string, error) {
	newest, ok := minor(v.APIVersion)
	if !ok {
		return "", errors.New("the endpoint answers, but not as Docker does")
	}
	oldest, ok := minor(v.MinAPIVersion)
	if !ok {
		oldest = 0
	}
	low, _ := minor(oldestAPI)
	high, _ := minor(newestAPI)
	switch {
	case newest < low:
		return "", fmt.Errorf("this Docker is too old: it speaks API %s and Marmot needs %s, which Docker 19.03 brought", v.APIVersion, oldestAPI)
	case oldest > high:
		return "", fmt.Errorf("this Docker is too new: it needs API %s and this plugin speaks up to %s. Update the Docker plugin", v.MinAPIVersion, newestAPI)
	case newest < high:
		return v.APIVersion, nil
	}
	return newestAPI, nil
}

// minor returns the minor number of an API version, whose major number has always been 1.
func minor(version string) (int, bool) {
	rest, ok := strings.CutPrefix(version, "1.")
	n, err := strconv.Atoi(rest)
	return n, ok && err == nil
}

var errAnswer = errors.New("the answer is not what Docker sends")

// get reads one JSON answer into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	body, err := c.open(ctx, path, query)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	if err := json.NewDecoder(io.LimitReader(body, maxAnswer)).Decode(out); err != nil {
		if ctx.Err() != nil {
			return c.late()
		}
		// A JSON error can quote what it read, so it is not passed on.
		return fmt.Errorf("GET %s: %w", path, errAnswer)
	}
	return nil
}

func (c *client) late() error {
	return fmt.Errorf("Docker at %s did not answer in time", c.name) //nolint:staticcheck // a sentence that starts with a name
}

// open sends one GET and returns the body of a successful answer.
func (c *client) open(ctx context.Context, path string, query url.Values) (io.ReadCloser, error) {
	return c.send(ctx, http.MethodGet, path, query)
}

func (c *client) send(ctx context.Context, method, path string, query url.Values) (io.ReadCloser, error) {
	target := c.base
	if c.api != "" {
		target += "/v" + c.api
	}
	target += path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Header.Set("User-Agent", "marmot-plugin-docker")
	res, err := c.http.Do(req)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, c.late()
	}
	if err != nil {
		return nil, fmt.Errorf("Docker does not answer at %s: %w", c.name, plainCause(err)) //nolint:staticcheck // a sentence that starts with a name
	}
	// A change is answered with no content, or with not modified when there was nothing to do.
	if res.StatusCode == http.StatusOK || (method == http.MethodPost && (res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified)) {
		return res.Body, nil
	}
	defer func() { _ = res.Body.Close() }()
	watchers, _ := strconv.Atoi(res.Header.Get("Marmot-Watchers"))
	return nil, &apiError{status: res.StatusCode, call: method + " " + path, watchers: watchers, level: res.Header.Get("Marmot-Level")}
}

// plainCause leaves out the calls and addresses that Go puts before what went wrong.
func plainCause(err error) error {
	var dns *net.DNSError
	var errno syscall.Errno
	var u *url.Error
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return errors.New("no such host")
	case errors.As(err, &errno):
		return errno
	case errors.As(err, &u):
		return u.Err
	}
	return err
}

// containerItem is one entry of the container list, with only what the plugin uses.
type containerItem struct {
	ID     string `json:"Id"`
	Image  string
	State  string
	Labels map[string]string
	Mounts []struct{ Name string }
}

// containerInfo is what inspect says about a container, with only what the plugin uses. What can hold a secret and is not needed, such as commands, what a health check printed and log driver options, is not decoded at all.
type containerInfo struct {
	ID           string `json:"Id"`
	Name         string
	Image        string
	RestartCount int
	State        struct {
		Status     string
		OOMKilled  bool
		ExitCode   int
		Error      string
		StartedAt  time.Time
		FinishedAt time.Time
		Health     *struct {
			Status        string
			FailingStreak int
			Log           []struct {
				End      time.Time
				ExitCode int
			}
		}
	}
	Config struct {
		Image  string
		Tty    bool
		Labels map[string]string
		// Env is read only by envNames.
		Env []string
	}
	HostConfig struct {
		NetworkMode   string
		PidMode       string
		Privileged    bool
		AutoRemove    bool
		RestartPolicy struct {
			Name              string
			MaximumRetryCount int
		}
		PortBindings map[string][]portBinding
	}
	NetworkSettings struct {
		Ports    map[string][]portBinding
		Networks map[string]struct{ IPAddress string }
	}
	Mounts []struct {
		Type        string
		Name        string
		Source      string
		Destination string
		RW          bool
	}
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string
}

type imageInfo struct {
	ID          string `json:"Id"`
	RepoTags    []string
	RepoDigests []string
	Created     int64
	Size        int64
	Labels      map[string]string
}

type networkInfo struct {
	Name     string
	Driver   string
	Scope    string
	Internal bool
	IPAM     struct {
		Config []struct{ Subnet string }
	}
	Labels map[string]string
}

type volumeInfo struct {
	Name       string
	Driver     string
	Mountpoint string
	Labels     map[string]string
}

type hostInfo struct {
	Name              string
	OperatingSystem   string
	Architecture      string
	Driver            string
	SecurityOptions   []string
	ContainersRunning int
	ContainersPaused  int
	ContainersStopped int
	Images            int
}

func (c *client) info(ctx context.Context) (*hostInfo, error) {
	var out hostInfo
	return &out, c.get(ctx, "/info", nil, &out)
}

func (c *client) containers(ctx context.Context) ([]containerItem, error) {
	var out []containerItem
	err := c.get(ctx, "/containers/json", url.Values{"all": {"true"}}, &out)
	return out, err
}

func (c *client) container(ctx context.Context, name string) (*containerInfo, error) {
	var out containerInfo
	if err := c.get(ctx, "/containers/"+url.PathEscape(name)+"/json", nil, &out); err != nil {
		return nil, err
	}
	out.Name = strings.TrimPrefix(out.Name, "/")
	return &out, nil
}

// inspectAll returns the settings of the listed containers, by name.
func (c *client) inspectAll(ctx context.Context, items []containerItem) ([]*containerInfo, error) {
	var out []*containerInfo
	for _, item := range items {
		info, err := c.container(ctx, item.ID)
		if isNotFound(err) {
			// It was removed since the list was read.
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b *containerInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// named returns the container of exactly this name. Docker also answers to an ID or the start of one, but the answer has to be about the container a person would check.
func (c *client) named(ctx context.Context, name string) (*containerInfo, error) {
	info, err := c.container(ctx, name)
	if err == nil && info.Name != name {
		return nil, &apiError{status: http.StatusNotFound, call: "reading " + name}
	}
	return info, err
}

// oneOff knows what docker compose run started: a run and not a service.
func oneOff(labels map[string]string) bool { return strings.EqualFold(labels[labelOneOff], "true") }

func services(items []containerItem) []containerItem {
	return slices.DeleteFunc(slices.Clone(items), func(i containerItem) bool { return oneOff(i.Labels) })
}

func (c *client) everyContainer(ctx context.Context) ([]*containerInfo, error) {
	items, err := c.containers(ctx)
	if err != nil {
		return nil, err
	}
	return c.inspectAll(ctx, items)
}

func (c *client) images(ctx context.Context) ([]imageInfo, error) {
	var out []imageInfo
	err := c.get(ctx, "/images/json", nil, &out)
	return out, err
}

func (c *client) networks(ctx context.Context) ([]networkInfo, error) {
	var out []networkInfo
	err := c.get(ctx, "/networks", nil, &out)
	return out, err
}

// volumes also reports whether the list is complete: when a volume driver does not answer, Docker leaves out its volumes, warns and still says 200.
func (c *client) volumes(ctx context.Context) (list []volumeInfo, complete bool, err error) {
	var out struct {
		Volumes  []volumeInfo
		Warnings []string
	}
	err = c.get(ctx, "/volumes", nil, &out)
	return out.Volumes, len(out.Warnings) == 0, err
}
