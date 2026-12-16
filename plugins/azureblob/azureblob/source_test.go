package azureblob

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSource_Validate(t *testing.T) {
	tests := []struct {
		name      string
		config    map[string]interface{}
		expectErr bool
		errMsg    string
	}{
		{
			name: "valid config with connection string",
			config: map[string]interface{}{
				"connection_string": "DefaultEndpointsProtocol=https;AccountName=test;AccountKey=key123;EndpointSuffix=core.windows.net",
			},
			expectErr: false,
		},
		{
			name: "valid config with account name and key",
			config: map[string]interface{}{
				"account_name": "testaccount",
				"account_key":  "testkey123",
			},
			expectErr: false,
		},
		{
			name: "valid config with custom endpoint",
			config: map[string]interface{}{
				"account_name": "devstoreaccount1",
				"account_key":  "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw==",
				"endpoint":     "http://localhost:10000/devstoreaccount1",
			},
			expectErr: false,
		},
		{
			name:      "missing connection string and account name",
			config:    map[string]interface{}{},
			expectErr: true,
			errMsg:    "either connection_string or account_name must be provided",
		},
		{
			name: "account name without key",
			config: map[string]interface{}{
				"account_name": "testaccount",
			},
			expectErr: true,
			errMsg:    "account_key is required when using account_name",
		},
		{
			name: "config with filter",
			config: map[string]interface{}{
				"connection_string": "DefaultEndpointsProtocol=https;AccountName=test;AccountKey=key123;EndpointSuffix=core.windows.net",
				"filter": map[string]interface{}{
					"include": []string{"^data-.*"},
					"exclude": []string{".*-temp$"},
				},
			},
			expectErr: false,
		},
		{
			name: "config with all options",
			config: map[string]interface{}{
				"connection_string":  "DefaultEndpointsProtocol=https;AccountName=test;AccountKey=key123;EndpointSuffix=core.windows.net",
				"include_metadata":   true,
				"include_blob_count": false,
				"tags":               []string{"azure", "storage"},
			},
			expectErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Source{}
			_, err := s.Validate(pluginsdk.RawConfig(tt.config))

			if tt.expectErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSource_ValidateDefaults(t *testing.T) {
	s := &Source{}
	config := map[string]interface{}{
		"connection_string": "DefaultEndpointsProtocol=https;AccountName=test;AccountKey=key123;EndpointSuffix=core.windows.net",
	}

	_, err := s.Validate(pluginsdk.RawConfig(config))
	require.NoError(t, err)

	assert.NotNil(t, s.config)
	assert.Equal(t, "DefaultEndpointsProtocol=https;AccountName=test;AccountKey=key123;EndpointSuffix=core.windows.net", s.config.ConnectionString)
}

// TestDiscoverIncludeMetadataDefault checks Discover applies the documented include_metadata default of true when the key is absent, so it asks for and keeps container metadata, and keeps an explicit false.
func TestDiscoverIncludeMetadataDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta := ""
		if strings.Contains(r.URL.Query().Get("include"), "metadata") {
			meta = "<Metadata><team>data</team></Metadata>"
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults ServiceEndpoint="http://` + r.Host + `/"><Containers><Container><Name>landing</Name><Properties><Last-Modified>Thu, 01 Jan 2026 00:00:00 GMT</Last-Modified><Etag>"0x1"</Etag></Properties>` + meta + `</Container></Containers><NextMarker /></EnumerationResults>`))
	}))
	defer srv.Close()

	conn := "DefaultEndpointsProtocol=http;AccountName=devstoreaccount1;AccountKey=Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw==;BlobEndpoint=" + srv.URL + "/devstoreaccount1;"
	discover := func(extra map[string]interface{}) map[string]interface{} {
		raw := pluginsdk.RawConfig{"connection_string": conn}
		for k, v := range extra {
			raw[k] = v
		}
		result, err := (&Source{}).Discover(context.Background(), raw)
		require.NoError(t, err)
		require.Len(t, result.Assets, 1)
		return result.Assets[0].Metadata
	}

	assert.Equal(t, "data", discover(nil)["custom_team"], "include_metadata should default to true")
	assert.NotContains(t, discover(map[string]interface{}{"include_metadata": false}), "custom_team", "an explicit false should be kept")
}
