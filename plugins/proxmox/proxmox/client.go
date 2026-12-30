package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	callTimeout = 30 * time.Second
	// agentTimeout is longer than the 8 seconds Proxmox itself gives a guest's agent, and toolTimeout leaves a tool time to answer without the part that hangs.
	agentTimeout = 10 * time.Second
	toolTimeout  = 12 * time.Second
	// maxAnswer bounds one JSON answer, so a wrong address cannot fill the memory.
	maxAnswer = 64 << 20
	// maxCalls is how many calls run at once: enough to be quick and few enough for a small server.
	maxCalls = 4
)

// apiError is an answer that is not a success. It keeps the status and never Proxmox's message, which can quote a guest's settings.
type apiError struct {
	status int
	call   string
	token  string
}

func (e *apiError) Error() string {
	switch {
	case e.status == http.StatusUnauthorized:
		return fmt.Sprintf("Proxmox doesn't accept the token %s. Check its name and secret, and that it hasn't expired or been removed", e.token) //nolint:staticcheck // a sentence that starts with a name
	case e.status == http.StatusForbidden && strings.HasPrefix(e.call, http.MethodPost):
		return fmt.Sprintf("the token %s may not call %s. Give it a role with %s on that guest", e.token, e.call, privilegePower)
	case e.status == http.StatusForbidden:
		return fmt.Sprintf("the token %s may not call %s. Give it the role PVEAuditor on /, with Propagate ticked", e.token, e.call)
	case e.status < 400, e.status == http.StatusNotFound:
		return fmt.Sprintf("%s: what answers there is not Proxmox VE, or a version without this call. Check the address and port", e.call)
	case e.status >= 595:
		// Proxmox uses these numbers when the node it passes a call on to does not answer.
		return fmt.Sprintf("%s: the node doesn't answer", e.call)
	}
	return fmt.Sprintf("%s: Proxmox answered %s", e.call, strings.TrimSpace(strconv.Itoa(e.status)+" "+http.StatusText(e.status)))
}

var (
	errAnswer  = errors.New("what answers there is not Proxmox VE. Check the address and port")
	errTimeout = errors.New("did not answer in time")
)

// client reads the Proxmox VE API. The one thing it sends besides is the change in post.
type client struct {
	http *http.Client
	s    *settings
	// as is the token it calls with.
	as apiToken
	// timeout bounds one call.
	timeout time.Duration
}

func newClient(s *settings) *client {
	return &client{s: s, as: s.apiToken, timeout: callTimeout, http: &http.Client{
		// Proxy stays unset: the server is reached directly, whatever HTTPS_PROXY says.
		Transport: &http.Transport{
			TLSClientConfig:     s.trust().TLSConfig(),
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConnsPerHost: maxCalls,
		},
		// A redirect would carry the token to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// trust is how the server's certificate is checked. Home servers usually have one they made themselves.
func (s *settings) trust() pluginsdk.CertificateTrust {
	return pluginsdk.CertificateTrust{
		Product: "Proxmox", Fingerprint: s.fingerprint,
		Where: "the one Proxmox shows for this node under System, Certificates (pveproxy-ssl.pem if it is listed, else pve-ssl.pem)",
	}
}

// withTools is the same client with the token for changes.
func (c *client) withTools() *client {
	other := *c
	other.as = *c.s.tools
	return &other
}

func (c *client) close() { c.http.CloseIdleConnections() }

// path joins the segments of an API path and escapes each, so a name can never reach another call.
func path(segments ...string) string {
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return "/" + strings.Join(segments, "/")
}

// get reads the data of one answer into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.send(ctx, http.MethodGet, path, query, nil, out)
}

// send makes one call and reads the data of its answer into out.
func (c *client) send(ctx context.Context, method, path string, query, form url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	call := method + " " + path
	target := "https://" + c.s.address + "/api2/json" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return fmt.Errorf("%s: %w", call, err)
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.as.name+"="+c.as.secret)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("User-Agent", "marmot-plugin-proxmox")
	res, err := c.http.Do(req)
	if err != nil {
		return c.unreachable(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return &apiError{status: res.StatusCode, call: call, token: c.as.name}
	}
	var answer struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&answer); err != nil {
		if ctx.Err() != nil {
			return c.unreachable(ctx.Err())
		}
		return errAnswer
	}
	// An empty list is an answer and null is none: taken for empty, it would remove what the catalog knows.
	if answer.Data == nil || string(answer.Data) == "null" {
		return fmt.Errorf("%s: Proxmox answered without any data", call)
	}
	if err := json.Unmarshal(answer.Data, out); err != nil {
		// A JSON error can quote what it read, so it is not passed on.
		return fmt.Errorf("%s: this version of Proxmox VE answers in a form the plugin doesn't know", call)
	}
	return nil
}

// unreachable says what a failed connection means, since a person sees it while setting up.
func (c *client) unreachable(err error) error {
	var untrusted *pluginsdk.CertificateError
	if errors.As(c.s.trust().Explain(err), &untrusted) {
		return untrusted
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return fmt.Errorf("Proxmox at %s %w", c.s.address, errTimeout) //nolint:staticcheck // a sentence that starts with a name
	}
	// Only the network's own errors are passed on. The rest can quote what the server sent.
	reason := errors.New("what answers there doesn't speak HTTPS as Proxmox VE does")
	var network *net.OpError
	switch {
	case errors.As(err, &network):
		reason = network
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		reason = errors.New("it closed the connection")
	}
	hint := ""
	if _, port, _ := net.SplitHostPort(c.s.address); port != defaultPort {
		hint = ". Proxmox listens on port " + defaultPort + " unless something is in front of it"
	}
	return fmt.Errorf("cannot reach Proxmox at %s: %w%s", c.s.address, reason, hint)
}

// number is a count Proxmox may send as a number or as text.
type number float64

func (n *number) UnmarshalJSON(data []byte) error {
	text := strings.Trim(string(data), `"`)
	if text == "null" || text == "" {
		return nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		// A usage Proxmox could not work out.
		return nil
	}
	*n = number(f)
	return err
}

// flag is a yes or no Proxmox may send as 1, "1" or true.
type flag bool

func (f *flag) UnmarshalJSON(data []byte) error {
	text := strings.Trim(string(data), `"`)
	*f = text == "1" || text == "true"
	return nil
}

// permissions maps each path the token has rights on to its privileges, with whether each also holds below that path.
type permissions map[string]map[string]flag

func (c *client) permissions(ctx context.Context) (permissions, error) {
	var out permissions
	err := c.get(ctx, "/access/permissions", nil, &out)
	return out, err
}

// member is the cluster itself or one of its nodes. A node that is alone comes without a cluster.
type member struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	Online flag   `json:"online"`
}

// resource is a node, a guest or a node's view of a storage.
type resource struct {
	Type     string `json:"type"`
	Node     string `json:"node"`
	VMID     number `json:"vmid"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Template flag   `json:"template"`
	Tags     string `json:"tags"`
	Pool     string `json:"pool"`
	HAState  string `json:"hastate"`
	Lock     string `json:"lock"`
	Uptime   number `json:"uptime"`
	CPU      number `json:"cpu"`
	MaxCPU   number `json:"maxcpu"`
	Mem      number `json:"mem"`
	MaxMem   number `json:"maxmem"`
	Disk     number `json:"disk"`
	MaxDisk  number `json:"maxdisk"`
	Storage  string `json:"storage"`
	Kind     string `json:"plugintype"`
	Content  string `json:"content"`
	Shared   flag   `json:"shared"`
}

const (
	kindVM = "qemu"
	kindCT = "lxc"
)

func (r *resource) isGuest() bool { return r.Type == kindVM || r.Type == kindCT }

// stateUnknown is what Proxmox says of a guest when the service that watches the guests of a node has stopped reporting.
const stateUnknown = "unknown"

func (r *resource) id() string { return strconv.Itoa(int(r.VMID)) }

// storageConfig is where a storage on another machine lives. The user names and fingerprints beside it are not decoded.
type storageConfig struct {
	Storage   string `json:"storage"`
	Server    string `json:"server"`
	Export    string `json:"export"`
	Share     string `json:"share"`
	Datastore string `json:"datastore"`
	Path      string `json:"path"`
	Pool      string `json:"pool"`
}

type nodeStatus struct {
	Version string   `json:"pveversion"`
	Uptime  number   `json:"uptime"`
	CPU     number   `json:"cpu"`
	Load    []number `json:"loadavg"`
	CPUInfo struct {
		Model string `json:"model"`
		CPUs  number `json:"cpus"`
	} `json:"cpuinfo"`
	Memory usage `json:"memory"`
	RootFS usage `json:"rootfs"`
}

type usage struct {
	Total number `json:"total"`
	Used  number `json:"used"`
}

type snapshot struct {
	Name   string `json:"name"`
	Time   number `json:"snaptime"`
	Memory flag   `json:"vmstate"`
}

// currentState is the entry Proxmox adds to the snapshots for the guest as it is now.
const currentState = "current"

func (c *client) resources(ctx context.Context) ([]resource, error) {
	var out []resource
	err := c.get(ctx, "/cluster/resources", nil, &out)
	return out, err
}

func (c *client) members(ctx context.Context) ([]member, error) {
	var out []member
	err := c.get(ctx, "/cluster/status", nil, &out)
	return out, err
}

// noBackupJob returns the guests that no backup job covers.
func (c *client) noBackupJob(ctx context.Context) (map[number]bool, error) {
	var list []struct {
		VMID number `json:"vmid"`
	}
	if err := c.get(ctx, "/cluster/backup-info/not-backed-up", nil, &list); err != nil {
		return nil, err
	}
	out := map[number]bool{}
	for _, g := range list {
		out[g.VMID] = true
	}
	return out, nil
}

func (c *client) nodeStatus(ctx context.Context, node string) (*nodeStatus, error) {
	var out nodeStatus
	return &out, c.get(ctx, path("nodes", node, "status"), nil, &out)
}

// snapshots lists a guest's snapshots without the notes people write on them.
func (c *client) snapshots(ctx context.Context, g *resource) ([]snapshot, error) {
	var all []snapshot
	if err := c.get(ctx, path("nodes", g.Node, g.Type, g.id(), "snapshot"), nil, &all); err != nil {
		return nil, err
	}
	out := []snapshot{}
	for _, s := range all {
		if s.Name != currentState {
			out = append(out, s)
		}
	}
	return out, nil
}
