package tailscale

import (
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPublishedAPI holds what the plugin reads against what Tailscale publishes: the fields in its own Go client and the calls each scope allows in its documentation. Both are downloaded for the run and no part is kept here. It never calls the Tailscale API. It runs when MARMOT_TAILSCALE_PUBLISHED_API is set.
func TestPublishedAPI(t *testing.T) {
	if os.Getenv("MARMOT_TAILSCALE_PUBLISHED_API") == "" {
		t.Skip("set MARMOT_TAILSCALE_PUBLISHED_API=1 to download Tailscale's client and documentation and check against them")
	}
	fetch := func(url string) string {
		client := http.Client{Timeout: time.Minute}
		res, err := client.Get(url)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		require.Equal(t, http.StatusOK, res.StatusCode, url)
		data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		require.NoError(t, err)
		return strings.ToLower(string(data))
	}
	const source = "https://raw.githubusercontent.com/tailscale/tailscale-client-go-v2/main/"
	for file, types := range map[string][]any{
		"devices.go":          {device{}},
		"tailnet_settings.go": {management{}},
		"policyfile.go":       {policy{}, rule{}, policyTest{}},
	} {
		text := fetch(source + file)
		for _, v := range types {
			for field := range reflect.TypeOf(v).Fields() {
				// The client doesn't know SSH tests, which the policy syntax page documents.
				if name := strings.ToLower(field.Tag.Get("json")); name != "" && name != "sshtests" {
					assert.Contains(t, text, `json:"`+name, "%s in %s", name, file)
				}
			}
		}
	}

	page := fetch("https://tailscale.com/docs/reference/trust-credentials")
	for scope, calls := range map[string][]string{
		scopeDevices: {"get /api/v2/tailnet/{tailnet}/devices"},
		scopePolicy:  {"get /api/v2/tailnet/{tailnet}/acl", "post /api/v2/tailnet/{tailnet}/acl/validate", "get /api/v2/tailnet/{tailnet}/settings"},
		scopePosture: nil,
	} {
		assert.Contains(t, page, scope)
		for _, c := range calls {
			assert.Contains(t, page, c)
		}
	}
}
