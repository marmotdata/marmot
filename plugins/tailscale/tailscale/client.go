package tailscale

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	callTimeout = 60 * time.Second
	// toolTimeout leaves a tool time to answer without the part that hangs.
	toolTimeout = 12 * time.Second
	// maxAnswer bounds one answer, so a wrong address cannot fill the memory.
	maxAnswer = 64 << 20

	jsonType   = "application/json"
	hujsonType = "application/hujson"
)

// The scopes Marmot asks for. Tailscale wants the third wherever the second is used.
const (
	scopeDevices = "devices:core:read"
	scopePolicy  = "policy_file:read"
	scopePosture = "devices:posture_attributes:read"
)

// covering lists the scopes that hold each scope Marmot asks for, the names from before November 2024 included.
var covering = map[string][]string{
	scopeDevices: {scopeDevices, "devices:core", "devices", "devices:read", "acl", "acl:read", "routes", "routes:read", "all", "all:read"},
	scopePolicy:  {scopePolicy, "policy_file", "acl", "acl:read", "all", "all:read"},
	scopePosture: {scopePosture, "devices:posture_attributes", "devices", "devices:read", "acl", "acl:read", "all", "all:read"},
}

// apiError is an answer that is not a success. It keeps the status and never Tailscale's message, which can quote the policy file.
type apiError struct {
	status int
	call   string
}

func (e *apiError) Error() string {
	switch {
	case e.status == http.StatusUnauthorized:
		return "Tailscale stopped accepting Marmot's sign-in halfway. Check on the Trust credentials page that the OAuth client wasn't revoked, then run this again"
	case e.status == http.StatusTooManyRequests:
		return "Tailscale asks Marmot to call less often. Try again in a few minutes"
	case e.status == http.StatusForbidden:
		return fmt.Sprintf("Tailscale refuses %s with this OAuth client", e.call)
	case e.status < 400, e.status == http.StatusNotFound:
		return fmt.Sprintf("%s: what answers there is not the Tailscale API", e.call)
	}
	return fmt.Sprintf("%s: Tailscale answered %d %s", e.call, e.status, http.StatusText(e.status))
}

var (
	errSignIn = errors.New("Tailscale doesn't accept the client ID and secret. Check that both are from the same OAuth client and that it wasn't revoked") //nolint:staticcheck // a sentence that starts with a name
	errNoData = errors.New("Tailscale answered in a form this plugin doesn't know")                                                                        //nolint:staticcheck // a sentence that starts with a name
)

// client reads the Tailscale API. Its only POSTs are the sign-in and the check of a policy, which Tailscale documents as changing nothing.
type client struct {
	http    *http.Client
	config  *Config
	timeout time.Duration
	token   string
	// scopes is what the credential may do, and nil when Tailscale didn't say.
	scopes []string
}

// connect signs in. The token is good for an hour and lives only as long as the client.
func connect(ctx context.Context, config *Config, timeout time.Duration) (*client, error) {
	c := &client{config: config, timeout: timeout, http: &http.Client{
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		// A redirect would carry the secret or the token to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {config.ClientID}, "client_secret": {config.ClientSecret}}
	body, _, err := c.call(ctx, http.MethodPost, "/api/v2/oauth/token", "application/x-www-form-urlencoded", jsonType, []byte(form.Encode()))
	if err != nil {
		c.close()
		var refused *apiError
		if errors.As(err, &refused) && slices.Contains([]int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}, refused.status) {
			return nil, errSignIn
		}
		return nil, err
	}
	var answer struct {
		Token string `json:"access_token"`
		Scope string `json:"scope"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Token == "" {
		c.close()
		return nil, errNoData
	}
	c.token = answer.Token
	if scopes := strings.Fields(answer.Scope); len(scopes) > 0 {
		c.scopes = scopes
	}
	return c, nil
}

func (c *client) close() { c.http.CloseIdleConnections() }

// call sends one request and returns the body of a success.
func (c *client) call(ctx context.Context, method, path, contentType, accept string, body []byte) ([]byte, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	name, _, _ := strings.Cut(method+" "+path, "?")
	req, err := http.NewRequestWithContext(ctx, method, c.config.APIURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: the request could not be made", name)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "marmot-plugin-tailscale")
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, unreachable(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	switch {
	case err != nil:
		return nil, nil, unreachable(err)
	case res.StatusCode != http.StatusOK:
		return nil, nil, &apiError{status: res.StatusCode, call: name}
	case len(data) > maxAnswer:
		return nil, nil, fmt.Errorf("%s: the answer is larger than Marmot reads", name)
	}
	return data, res.Header, nil
}

// unreachable says what a failed connection means, without the parts of an error that can quote a request or an answer.
func unreachable(err error) error {
	var timeout net.Error
	var network *net.OpError
	var certificate *tls.CertificateVerificationError
	switch {
	case errors.As(err, &certificate):
		return errors.New("cannot reach Tailscale: the certificate of what answers can't be checked. Something between Marmot and Tailscale may read the traffic")
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("Tailscale did not answer in time") //nolint:staticcheck // a sentence that starts with a name
	case errors.As(err, &network):
		return fmt.Errorf("cannot reach Tailscale: %w", network)
	}
	return errors.New("cannot reach Tailscale: the connection failed")
}

// tailnet is the path of the tailnet the credential belongs to, which Tailscale calls "-".
func tailnet(rest string) string { return "/api/v2/tailnet/-/" + rest }

// may reports whether the credential holds a scope, and whether Tailscale said so.
func (c *client) may(scope string) (held, known bool) {
	if c.scopes == nil {
		return false, false
	}
	return slices.ContainsFunc(c.scopes, func(s string) bool { return slices.Contains(covering[scope], s) }), true
}

// missing returns the scopes a refused call lacked. It is empty when the credential holds them all, and then the refusal is a failure.
func (c *client) missing(err error, scopes ...string) []string {
	var refused *apiError
	if !errors.As(err, &refused) || (refused.status != http.StatusForbidden && refused.status != http.StatusUnauthorized && refused.status != http.StatusNotFound) {
		return nil
	}
	var out []string
	for _, s := range scopes {
		if held, known := c.may(s); !held && (known || refused.status == http.StatusForbidden) {
			out = append(out, s)
		}
	}
	return out
}

var scopeForm = regexp.MustCompile(`^[a-z_]+(:[a-z_]+)*$`)

// excess says what the credential may do beyond what Marmot needs, and is empty when there is nothing to do about it.
func (c *client) excess() string {
	var change, read []string
	for _, s := range c.scopes {
		switch {
		case s == scopeDevices, s == scopePolicy, s == scopePosture, !scopeForm.MatchString(s):
		case strings.HasSuffix(s, ":read"):
			read = append(read, s)
		default:
			change = append(change, s)
		}
	}
	slices.Sort(change)
	slices.Sort(read)
	what := ""
	switch {
	case len(change) > 0:
		what = "can change your tailnet (" + strings.Join(change, ", ") + ")"
	case len(read) > 0:
		what = "can read more than Marmot needs (" + strings.Join(read, ", ") + ")"
	default:
		return ""
	}
	return fmt.Sprintf("The OAuth client %s. Make one with only %s, %s and %s, and revoke this one", what, scopeDevices, scopePolicy, scopePosture)
}

// clock is a time Tailscale sends as text, which is empty or in the year 1 when there is none.
type clock struct{ time.Time }

func (t *clock) UnmarshalJSON(data []byte) error {
	if text := string(data); text == `""` || text == "null" {
		return nil
	}
	var read time.Time
	if err := json.Unmarshal(data, &read); err != nil {
		return err
	}
	if read.Year() > 1 {
		t.Time = read.UTC()
	}
	return nil
}

func (t clock) String() string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// device is what Marmot reads of a device. Its keys, serial numbers and public addresses are not decoded.
type device struct {
	NodeID          string   `json:"nodeId"`
	Name            string   `json:"name"`
	Hostname        string   `json:"hostname"`
	Addresses       []string `json:"addresses"`
	OS              string   `json:"os"`
	User            string   `json:"user"`
	Tags            []string `json:"tags"`
	ClientVersion   string   `json:"clientVersion"`
	UpdateAvailable bool     `json:"updateAvailable"`
	Created         clock    `json:"created"`
	Expires         clock    `json:"expires"`
	ExpiryDisabled  bool     `json:"keyExpiryDisabled"`
	Authorized      bool     `json:"authorized"`
	External        bool     `json:"isExternal"`
	Ephemeral       bool     `json:"isEphemeral"`
	BlocksIncoming  bool     `json:"blocksIncomingConnections"`
	SSH             bool     `json:"sshEnabled"`
	Connected       *bool    `json:"connectedToControl"`
	LastSeen        clock    `json:"lastSeen"`
	LockError       string   `json:"tailnetLockError"`
	Advertised      []string `json:"advertisedRoutes"`
	Enabled         []string `json:"enabledRoutes"`
}

// devices lists every device with its routes, which Tailscale leaves out unless asked for all fields.
func (c *client) devices(ctx context.Context) ([]*device, error) {
	body, _, err := c.call(ctx, http.MethodGet, tailnet("devices?fields=all"), "", jsonType, nil)
	if err != nil {
		if lacks := c.missing(err, scopeDevices); lacks != nil {
			return nil, fmt.Errorf("the OAuth client may not read your devices, and without them there is nothing to show. Make one with the scope %s: %w", scopeDevices, err)
		}
		return nil, err
	}
	var answer struct {
		Devices []*device `json:"devices"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Devices == nil {
		// Taken for an empty list, this would remove every device from the catalog.
		return nil, errNoData
	}
	for _, d := range answer.Devices {
		if d == nil || d.NodeID == "" {
			return nil, errNoData
		}
	}
	slices.SortFunc(answer.Devices, func(a, b *device) int { return strings.Compare(a.NodeID, b.NodeID) })
	return answer.Devices, nil
}

// policy reads the policy file. version is the mark Tailscale gives this version of it.
func (c *client) policy(ctx context.Context) (p *policy, version string, err error) {
	body, header, err := c.call(ctx, http.MethodGet, tailnet("acl"), "", hujsonType, nil)
	if err != nil {
		return nil, "", err
	}
	if p, err = parsePolicy(body); err != nil {
		return nil, "", fmt.Errorf("Tailscale sent a policy file this plugin can't read: %w", err) //nolint:staticcheck // a sentence that starts with a name
	}
	version = strings.Trim(strings.TrimPrefix(header.Get("Etag"), "W/"), `"`)
	if !versionForm.MatchString(version) {
		version = ""
	}
	return p, version, nil
}

var versionForm = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

// management says whether the policy file is kept somewhere else, such as in a Git repository.
type management struct {
	Elsewhere bool   `json:"aclsExternallyManagedOn"`
	Link      string `json:"aclsExternalLink"`
}

func (c *client) management(ctx context.Context) (*management, error) {
	body, _, err := c.call(ctx, http.MethodGet, tailnet("settings"), "", jsonType, nil)
	if err != nil {
		return nil, err
	}
	var m management
	if json.Unmarshal(body, &m) != nil {
		return nil, errNoData
	}
	m.Link = cleanLink(m.Link)
	return &m, nil
}

// cleanLink drops a user, a password, a query and a fragment, where a token can stand.
func cleanLink(text string) string {
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// verdict is Tailscale's answer to a check. Its texts can quote what was checked and never leave the plugin as they are.
type verdict struct {
	Message string `json:"message"`
	Data    []struct {
		User     string   `json:"user"`
		Errors   []string `json:"errors"`
		Warnings []string `json:"warnings"`
	} `json:"data"`
}

// onlyWarnings is the message Tailscale documents for a policy it accepts and has something to say about.
const onlyWarnings = "warning(s) found"

// passed reports whether Tailscale found nothing wrong. Any message it doesn't document for that counts as a refusal.
func (v *verdict) passed() bool {
	if v.Message != "" && v.Message != onlyWarnings {
		return false
	}
	for _, d := range v.Data {
		if len(d.Errors) > 0 {
			return false
		}
	}
	return true
}

// validate has Tailscale check a whole policy file, or a list of tests against the policy in force. Neither changes anything.
func (c *client) validate(ctx context.Context, contentType string, body []byte) (*verdict, error) {
	answer, _, err := c.call(ctx, http.MethodPost, tailnet("acl/validate"), contentType, jsonType, body)
	if err != nil {
		return nil, err
	}
	var v verdict
	if len(bytes.TrimSpace(answer)) > 0 && json.Unmarshal(answer, &v) != nil {
		return nil, errNoData
	}
	return &v, nil
}
