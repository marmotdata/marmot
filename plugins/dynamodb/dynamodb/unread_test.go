package dynamodb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// discoverWith runs a discovery of the tables orders and billing on a server that refuses to describe the ones in refused with the given error.
func discoverWith(t *testing.T, refused map[string]string) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		body, _ := io.ReadAll(r.Body)
		var in struct{ TableName string }
		_ = json.Unmarshal(body, &in)
		_, call, _ := strings.Cut(r.Header.Get("X-Amz-Target"), ".")
		switch {
		case call == "ListTables":
			_, _ = io.WriteString(w, `{"TableNames":["orders","billing"]}`)
		case call == "DescribeTable" && refused[in.TableName] == "":
			_, _ = fmt.Fprintf(w, `{"Table":{"TableName":%q,"TableStatus":"ACTIVE","ItemCount":3}}`, in.TableName)
		case call == "DescribeTable":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"__type":"com.amazonaws.dynamodb.v20120810#%s"}`, refused[in.TableName])
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(server.Close)
	return (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"credentials": map[string]any{
		"use_default": false, "id": "test", "secret": "test", "region": "us-east-1", "endpoint": server.URL,
	}})
}

// A table the login may list but not read is still there, so it is sent by its name.
func TestDiscoverSendsTheNameOfATableThatCannotBeRead(t *testing.T) {
	res, err := discoverWith(t, map[string]string{"billing": "AccessDeniedException"})
	require.NoError(t, err)
	require.Len(t, res.Assets, 2)
	assert.EqualValues(t, 3, res.Assets[0].Metadata["item_count"])
	assert.Equal(t, "mrn://asset/table/dynamodb/billing", *res.Assets[1].MRN)
	assert.Equal(t, "Table", res.Assets[1].Type)
	assert.Empty(t, res.Assets[1].Metadata)

	_, err = discoverWith(t, map[string]string{"billing": "AccessDeniedException", "orders": "AccessDeniedException"})
	require.Error(t, err, "a run that read no table at all has read nothing")

	res, err = discoverWith(t, map[string]string{"billing": "ResourceNotFoundException"})
	require.NoError(t, err)
	assert.Len(t, res.Assets, 1, "one deleted during the run is gone")
}
