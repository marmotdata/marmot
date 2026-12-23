package unraid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// callTimeout is long because Unraid may wake up slowly, and a tool sets a shorter limit of its own.
	callTimeout = 30 * time.Second
	// maxAnswer bounds one JSON answer, so a wrong address cannot fill the memory.
	maxAnswer = 64 << 20
)

// Every question the plugin can ask. They are fixed texts, so nothing a person or an assistant writes becomes part of one, and there is no mutation among them. Commands, labels, environments, comments, serial numbers and the key and token fields of vars are never asked for.
const (
	diskFields = `name status rotational size temp numErrors fsType fsSize fsFree fsUsed critical isSpinning`

	askServer     = `query MarmotServer { info { os { hostname } versions { core { unraid api } } } }`
	askArray      = `query MarmotArray { array { state parities { ` + diskFields + ` } disks { ` + diskFields + ` } caches { ` + diskFields + ` } boot { ` + diskFields + ` } parityCheckStatus { status date progress } } }`
	askHistory    = `query MarmotParityHistory { parityHistory { date duration status errors } }`
	askState      = `query MarmotState { vars { fsState startMode fsNumUnmountable mdNumDisabled mdNumMissing } }`
	askShares     = `query MarmotShares { shares { name free used } }`
	askContainers = `query MarmotContainers { docker { containers { names image state status autoStart ports { ip privatePort publicPort type } mounts } } }`
	// askUpdates is apart because Unraid before 7.2.5 doesn't have the field.
	askUpdates = `query MarmotUpdates { docker { containers { names isUpdateAvailable } } }`
	askVMs     = `query MarmotVMs { vms { domains { name state } } }`
)

// trouble is why Unraid didn't answer one question. Unraid's own text is never passed on.
type trouble int

const (
	// failed is any error the plugin doesn't know.
	failed trouble = iota
	// denied is a right the key lacks.
	denied
	// off is a service of the server that isn't running.
	off
	// missing is a field this version of Unraid doesn't have.
	missing
)

// noAnswer is the error for one question, after which others can still be asked.
type noAnswer struct{ why trouble }

func (e *noAnswer) Error() string {
	return [...]string{"Unraid answered with an error", "the key doesn't have the right", "it isn't running on the server", "this version of Unraid doesn't have it"}[e.why]
}

func why(err error) (trouble, bool) {
	var e *noAnswer
	if errors.As(err, &e) {
		return e.why, true
	}
	return failed, false
}

var (
	errKey     = errors.New("Unraid doesn't accept the API key. Check that you copied all of it and that it still exists under Settings, Management Access, API Keys")                       //nolint:staticcheck // a sentence that starts with a name
	errNoAPI   = errors.New("what answers there is not Unraid's API. Check the address. The API is part of Unraid from version 7.2, and on an older one it needs the plugin Unraid Connect") //nolint:staticcheck // as above
	errStarted = errors.New("the server answers, but Unraid's API behind it doesn't. If the server has just started, try again in a minute. If not, see Settings, Management Access, API")   //nolint:staticcheck // as above
	errTooMany = errors.New("Unraid refuses more calls for now. Try again in a minute")                                                                                                      //nolint:staticcheck // as above
	errForm    = errors.New("this version of Unraid answers in a form the plugin doesn't know")
)

// certificateWhere says where a person finds the fingerprint on the server itself.
const certificateWhere = "the one this command shows in Unraid's terminal: for f in /boot/config/ssl/certs/*_unraid_bundle.pem; do openssl x509 -noout -fingerprint -sha256 -in \"$f\"; done"

// client asks Unraid's API. It has no way to send anything but the questions above.
type client struct {
	http *http.Client
	base string
	key  string
	// trust checks the server's certificate.
	trust pluginsdk.CertificateTrust
}

func newClient(ctx context.Context, c *Config) *client {
	trust := pluginsdk.CertificateTrust{Product: provider, Where: certificateWhere, Fingerprint: c.Fingerprint}
	transport := pluginsdk.HTTPTransport(ctx)
	transport.TLSClientConfig = trust.TLSConfig()
	// The server is reached directly, or the key would also cross a proxy.
	transport.Proxy = nil
	return &client{base: c.Host, key: c.Key, trust: trust, http: &http.Client{
		Transport: transport, Timeout: callTimeout,
		// A redirect would carry the key to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) close() { c.http.CloseIdleConnections() }

type graphError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

// meaning sorts an error by what is known to stand in it.
func (e graphError) meaning() error {
	has := func(phrases ...string) bool {
		for _, p := range phrases {
			if strings.Contains(e.Message, p) {
				return true
			}
		}
		return false
	}
	switch {
	case e.Extensions.Code == "UNAUTHENTICATED", has("API key validation failed", "Invalid API key format", "No API key provided", "User not found", "Unauthorized"):
		return errKey
	case has("ThrottlerException", "Too Many Requests"):
		return errTooMany
	case e.Extensions.Code == "FORBIDDEN", has("Forbidden"):
		return &noAnswer{denied}
	case has("Cannot query field"):
		return &noAnswer{missing}
	case has("VMs are not available", "Libvirt is not running", "Docker socket unavailable", "ECONNREFUSED", "connect ENOENT"):
		return &noAnswer{off}
	}
	return &noAnswer{failed}
}

// ask puts one question and reads its answer into out. A field Unraid could not work out arrives as null beside an error, and the caller decides what a null means, so an error alone counts only when there are no data.
func (c *client) ask(ctx context.Context, question string, out any) error {
	body, err := json.Marshal(map[string]string{"query": question})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/graphql", bytes.NewReader(body))
	if err != nil {
		return errors.New("the address of the server can't be used")
	}
	req.Header.Set("x-api-key", c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "marmot-plugin-unraid")
	res, err := c.http.Do(req)
	if err != nil {
		return c.unreachable(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	var answer struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []graphError               `json:"errors"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&answer)
	switch {
	case ctx.Err() != nil:
		return c.unreachable(ctx, ctx.Err())
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return c.redirected(res)
	case res.StatusCode == http.StatusUnauthorized:
		return errKey
	case res.StatusCode == http.StatusTooManyRequests:
		return errTooMany
	case res.StatusCode >= 502 && res.StatusCode <= 504:
		return errStarted
	case err != nil, answer.Data == nil && len(answer.Errors) == 0:
		return errNoAPI
	}
	for _, value := range answer.Data {
		if string(value) != "null" {
			data, err := json.Marshal(answer.Data)
			if err != nil {
				return err
			}
			// A JSON error can quote what it read, so it is not passed on.
			if json.Unmarshal(data, out) != nil {
				return errForm
			}
			return nil
		}
	}
	worst := error(&noAnswer{failed})
	for _, e := range answer.Errors {
		m := e.meaning()
		w, one := why(m)
		if !one {
			return m
		}
		if w != failed {
			worst = m
		}
	}
	return worst
}

// redirected says where the server sends its visitors, which is what the address should have been.
func (c *client) redirected(res *http.Response) error {
	to, err := url.Parse(res.Header.Get("Location"))
	if err != nil || to.Hostname() == "" || (to.Scheme != "http" && to.Scheme != "https") || to.Scheme+"://"+to.Host == c.base {
		return errNoAPI
	}
	return fmt.Errorf("the server sends its visitors on to %s://%s. If that is your Unraid, enter it as the address", to.Scheme, to.Host)
}

// unreachable says what a failed connection means, since a person sees it while setting up.
func (c *client) unreachable(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	if explained := c.trust.Explain(err); explained != err { //nolint:errorlint // the same error comes back when it is not about a certificate
		return explained
	}
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return fmt.Errorf("Unraid at %s didn't answer in time: %w", c.base, context.DeadlineExceeded) //nolint:staticcheck // a sentence that starts with a name
	}
	// Only the network's own errors are passed on. The rest can quote what the server sent.
	scheme, _, _ := strings.Cut(c.base, ":")
	reason := "what answers there doesn't speak " + scheme
	var network *net.OpError
	if errors.As(err, &network) {
		reason = network.Error()
	}
	return fmt.Errorf("can't reach Unraid at %s: %s", c.base, reason)
}

// count is a number Unraid may send as a number, as text or not at all.
type count struct {
	n     float64
	known bool
}

func (c *count) UnmarshalJSON(data []byte) error {
	n, err := strconv.ParseFloat(strings.Trim(string(data), `"`), 64)
	// Unraid writes what it can't work out as null, NaN or nothing.
	*c = count{n: n, known: err == nil && n-n == 0}
	if !c.known {
		c.n = 0
	}
	return nil
}

// times returns the number in another unit.
func (c count) times(factor float64) count { return count{n: c.n * factor, known: c.known} }
