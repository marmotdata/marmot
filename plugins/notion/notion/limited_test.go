package notion

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestOnlyATokenGivenItsPagesIsRead(t *testing.T) {
	const search = "POST /v1/search"
	for name, tc := range map[string]struct {
		owner  string
		config pluginsdk.RawConfig
		closed bool
		asked  bool
	}{
		"internal integration":           {"workspace", nil, false, true},
		"personal access token":          {"user", nil, true, true},
		"a kind not known here":          {"planet", nil, true, true},
		"no kind told":                   {"", nil, true, true},
		"connected by picking pages":     {"user", pluginsdk.RawConfig{"connection": "conn-1"}, false, false},
		"personal, included by a choice": {"user", pluginsdk.RawConfig{"include_limited": true}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.owner = tc.owner
			raw := pluginsdk.RawConfig{"token": testToken}
			for k, v := range tc.config {
				raw[k] = v
			}
			result, err := (&Source{baseURL: f.srv.URL}).Discover(t.Context(), raw)
			require.NoError(t, err)
			assert.Len(t, result.Assets, 4)
			require.NotEmpty(t, result.Documentation)
			open := map[string]bool{}
			for _, st := range result.Statistics {
				open[st.AssetMRN] = st.MetricName == "marmot.text.open" && st.Value == 1
			}
			closed := map[string]bool{}
			for _, a := range result.Assets {
				if reason, ok := a.Metadata["text_closed_reason"]; ok {
					closed[*a.MRN] = true
					assert.Contains(t, reason, "include_limited")
				}
			}
			for _, d := range result.Documentation {
				assert.Equal(t, !tc.closed, open[d.MRN], d.MRN)
				assert.Equal(t, tc.closed, closed[d.MRN], d.MRN)
			}
			assert.Equal(t, tc.asked, f.requests[0] == "GET /v1/users/me")
		})
	}
}

func TestAKindThatCannotBeReadFailsTheRun(t *testing.T) {
	f := newFake(t)
	f.meStatus = http.StatusBadGateway
	_, err := (&Source{baseURL: f.srv.URL}).Discover(t.Context(), pluginsdk.RawConfig{"token": testToken})
	require.Error(t, err)
	assert.NotContains(t, f.requests, "POST /v1/search")
}
