package truenas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	dialTimeout = 15 * time.Second
	callTimeout = time.Minute
	// maxAnswer bounds one message, so a wrong address cannot fill the memory.
	maxAnswer = 64 << 20

	codeNoMethod = -32601
)

var (
	errSignIn = errors.New("TrueNAS doesn't let Marmot in") //nolint:staticcheck // a sentence that starts with a name
	errAnswer = errors.New("what answers there doesn't speak as TrueNAS does. Check the address, and that this is TrueNAS 25.04 or later")
)

// callError is TrueNAS refusing a call. It keeps the kind of error and never the reason TrueNAS gives, which can quote settings.
type callError struct {
	method string
	code   int
	name   string
}

func (e *callError) Error() string {
	switch {
	case e.denied():
		return fmt.Sprintf("the API key may not call %s. Give its user the role Readonly Admin", e.method)
	case e.missing():
		return fmt.Sprintf("this version of TrueNAS doesn't have %s. Marmot needs TrueNAS 25.04 or later", e.method)
	case e.name != "":
		return fmt.Sprintf("TrueNAS could not answer %s (%s)", e.method, e.name)
	}
	return fmt.Sprintf("TrueNAS could not answer %s (error %d)", e.method, e.code)
}

func (e *callError) denied() bool { return e.name == "EACCES" || e.name == "EPERM" }

func (e *callError) missing() bool { return e.code == codeNoMethod || e.name == "ENOMETHOD" }

// client is one signed-in connection. TrueNAS counts sign-ins and locks an address out after too many, so a run or a tool makes one and sends its calls down it one after the other.
type client struct {
	config   *Config
	conn     *websocket.Conn
	trust    pluginsdk.CertificateTrust
	last     int
	signedIn bool
	// rights are the names of the roles TrueNAS reports for the user.
	rights []string
}

func connect(ctx context.Context, config *Config) (*client, error) {
	c := &client{config: config, trust: pluginsdk.CertificateTrust{
		Product: "TrueNAS", Where: "the one your browser shows for the certificate of the TrueNAS web page", Fingerprint: config.Fingerprint,
	}}
	// Proxy stays unset: the server is reached directly, whatever HTTPS_PROXY says.
	dialer := websocket.Dialer{TLSClientConfig: c.trust.TLSConfig(), NetDialContext: pluginsdk.Dialer(ctx), HandshakeTimeout: dialTimeout}
	conn, answer, err := dialer.DialContext(ctx, "wss://"+config.address+"/api/current", http.Header{"User-Agent": {"marmot-plugin-truenas"}})
	if answer != nil && answer.Body != nil {
		_ = answer.Body.Close()
	}
	if err != nil {
		return nil, c.unreachable(err)
	}
	conn.SetReadLimit(maxAnswer)
	c.conn = conn
	if err := c.signIn(ctx); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *client) close() { _ = c.conn.Close() }

func (c *client) signIn(ctx context.Context) error {
	var answer struct {
		Type string `json:"response_type"`
		User struct {
			Privilege json.RawMessage `json:"privilege"`
		} `json:"user_info"`
	}
	err := c.call(ctx, "auth.login_ex", &answer, map[string]any{"mechanism": "API_KEY_PLAIN", "username": c.config.Username, "api_key": c.config.APIKey})
	var refused *callError
	if errors.As(err, &refused) && refused.name == "EOPNOTSUPP" {
		return fmt.Errorf("%w: its security settings don't allow API keys", errSignIn)
	}
	if err != nil {
		return err
	}
	switch answer.Type {
	case "SUCCESS":
		c.rights, c.signedIn = words(answer.User.Privilege), true
		return nil
	case "EXPIRED":
		return fmt.Errorf("%w: the API key has expired. Make a new one", errSignIn)
	case "DENIED":
		return fmt.Errorf("%w: the user %s has no access to TrueNAS. Give it TrueNAS Access with the role Readonly Admin", errSignIn, c.config.Username)
	case "REDIRECT":
		return fmt.Errorf("%w: this is the controller on standby. Enter the address both controllers share", errSignIn)
	case "OTP_REQUIRED":
		return fmt.Errorf("%w: it asks for a one-time password. Use an API key of a user that needs none", errSignIn)
	case "AUTH_ERR":
		return fmt.Errorf("%w: it doesn't accept this API key for the user %s. Check the key, and if it belongs to another user, enter that user in the advanced settings. A key that was ever sent without encryption is revoked and has to be reset", errSignIn, c.config.Username)
	}
	return errAnswer
}

// words returns every text in a JSON value. TrueNAS documents that a user's privilege is an object and not what is in it.
func words(data json.RawMessage) []string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	return out
}

// excess warns of a key that can do more than read, and is empty for one that can't.
func (c *client) excess() string {
	for _, right := range c.rights {
		if right == "FULL_ADMIN" || strings.HasSuffix(right, "_WRITE") || strings.HasSuffix(right, "_DELETE") {
			return fmt.Sprintf("The API key of the user %s can change your TrueNAS, and Marmot only needs to read. Give Marmot a key of a user with the role Readonly Admin and delete this one", c.config.Username)
		}
	}
	return ""
}

// call makes one call and decodes its result into out.
func (c *client) call(ctx context.Context, method string, out any, params ...any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.conn.Close() })
	defer stop()

	if params == nil {
		params = []any{}
	}
	c.last++
	id := c.last
	if err := c.conn.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return c.broken(ctx, err)
	}
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return c.broken(ctx, err)
		}
		var answer struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code int `json:"code"`
				Data *struct {
					Name string `json:"errname"`
				} `json:"data"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &answer) != nil {
			return errAnswer
		}
		if answer.Error != nil && (answer.ID == nil || *answer.ID == id) {
			e := &callError{method: method, code: answer.Error.Code}
			if answer.Error.Data != nil {
				e.name = errorName(answer.Error.Data.Name)
			}
			return e
		}
		// A notification, or an answer to something else.
		if answer.Method != "" || answer.ID == nil || *answer.ID != id {
			continue
		}
		// An empty list is an answer and null is none: taken for empty, it would remove what the catalog knows.
		if len(answer.Result) == 0 || string(answer.Result) == "null" {
			return fmt.Errorf("TrueNAS answered %s without any data", method) //nolint:staticcheck // a sentence that starts with a name
		}
		if json.Unmarshal(answer.Result, out) != nil {
			// A JSON error can quote what it read, so it is not passed on.
			return fmt.Errorf("this version of TrueNAS answers %s in a form the plugin doesn't know", method)
		}
		return nil
	}
}

// errorName keeps an error's name only when it looks like one, since the server picks it.
func errorName(name string) string {
	for _, r := range name {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return name[:min(len(name), 32)]
}

func (c *client) broken(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("TrueNAS at %s did not answer in time", c.config.address) //nolint:staticcheck // a sentence that starts with a name
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, websocket.ErrReadLimit):
		return errors.New("TrueNAS sent more than Marmot reads at once") //nolint:staticcheck // a sentence that starts with a name
	}
	hint := ""
	if !c.signedIn {
		hint = ". It does so for 10 minutes after too many sign-ins in a row"
	}
	return fmt.Errorf("TrueNAS at %s closed the connection%s", c.config.address, hint) //nolint:staticcheck // a sentence that starts with a name
}

// unreachable says what a failed connection means, since a person sees it while setting up.
func (c *client) unreachable(err error) error {
	err = c.trust.Explain(err)
	var untrusted *pluginsdk.CertificateError
	var network *net.OpError
	var timeout net.Error
	switch {
	case errors.As(err, &untrusted), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return fmt.Errorf("TrueNAS at %s did not answer in time", c.config.address) //nolint:staticcheck // a sentence that starts with a name
	case errors.As(err, &network):
		return fmt.Errorf("cannot reach TrueNAS at %s: %w", c.config.address, network)
	}
	return errAnswer
}

// query asks for the named fields of every item a query method lists, so nothing else leaves the server.
func query[T any](ctx context.Context, c *client, method string, filters []any, extra map[string]any, fields ...string) ([]T, error) {
	if filters == nil {
		filters = []any{}
	}
	options := map[string]any{"select": fields}
	if extra != nil {
		options["extra"] = extra
	}
	out := []T{}
	err := c.call(ctx, method, &out, filters, options)
	return out, err
}
