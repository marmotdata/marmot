package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// grpcRefuser refuses every config as a plugin process built before its
// errors crossed the wire field by field does: one gRPC status.
type grpcRefuser struct{}

func (grpcRefuser) Validate(plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return nil, status.Error(codes.Unknown, "host is required to sign in with Marmot's identity")
}

func (grpcRefuser) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return &plugin.DiscoveryResult{}, nil
}

var refuserSpec = []pluginsdk.ConfigField{
	{Name: "host", Label: "Host"},
	{Name: "credentials", Fields: []pluginsdk.ConfigField{{Name: "role_arn"}}},
}

func TestPluginFieldErrors(t *testing.T) {
	same := func(s string) string { return s }
	cases := map[string]struct {
		err  error
		want common.ValidationError
	}{
		"field errors keep their fields": {
			pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: "host", Message: "host is required"}}},
			common.ValidationError{Field: "host", Message: "host is required"},
		},
		"a gRPC refusal loses its wrapper and lands on the setting it names": {
			status.Error(codes.Unknown, "host is required to sign in with Marmot's identity"),
			common.ValidationError{Field: "host", Message: "host is required to sign in with Marmot's identity"},
		},
		"a nested setting by its path": {
			errors.New("credentials.role_arn: not an IAM role"),
			common.ValidationError{Field: "credentials.role_arn", Message: "credentials.role_arn: not an IAM role"},
		},
		"a refusal naming no setting stays on config": {
			status.Error(codes.InvalidArgument, "the cluster refused the connection"),
			common.ValidationError{Field: "config", Message: "the cluster refused the connection"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := pluginFieldErrors(tc.err, refuserSpec, same)
			assert.Equal(t, []common.ValidationError{tc.want}, got)
		})
	}
}

// Saving a pipeline a plugin process refuses shows the plugin's words on
// the setting, never gRPC's "rpc error: code = Unknown desc =".
func TestValidateConfigShowsPluginRefusalOnItsSetting(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	if _, err := plugin.GetRegistry().Get("schedtest-grpc-refuser"); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "schedtest-grpc-refuser", ConfigSpec: refuserSpec}, grpcRefuser{}))
	}
	h, _, _ := newTestHandler(t, storedSchedule("schedtest-grpc-refuser"))

	body, _ := json.Marshal(ValidateConfigRequest{PluginID: "schedtest-grpc-refuser", Config: map[string]interface{}{"audience": "marmot"}})
	rec := httptest.NewRecorder()
	h.validateConfig(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/validate", strings.NewReader(string(body))))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "rpc error")

	var resp ValidateConfigResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Valid)
	assert.Equal(t, []common.ValidationError{{Field: "host", Message: "host is required to sign in with Marmot's identity"}}, resp.Errors)
}
