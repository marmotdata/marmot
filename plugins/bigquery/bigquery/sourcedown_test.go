package bigquery

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// closedEndpoint returns an address nothing listens on, so every connection to it is refused.
func closedEndpoint(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}

// An unreachable API must fail the run within the connection check's bound, not after the whole discovery deadline: the BigQuery client retries a refused connection for as long as the context allows.
func TestDiscover_FailsFastWhenTheAPIIsUnreachable(t *testing.T) {
	t.Setenv("BIGQUERY_EMULATOR_HOST", closedEndpoint(t))
	source := &Source{connectTimeout: time.Second}
	config := pluginsdk.RawConfig{
		"project_id":              "e2e-project",
		"use_default_credentials": true,
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := source.Discover(ctx, config)
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("Discover was still running 15s after starting against an unreachable API, want an error once the 1s connection check expires")
	}
}

// A dataset listing that fails after the connection check must fail the run: succeeding without datasets would tell Marmot the whole project is gone, and Marmot would withdraw it.
func TestDiscover_DatasetListingFailureFailsTheRun(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/projects/e2e-project/datasets") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"kind":"bigquery#datasetList","datasets":[{"id":"e2e-project:sales","datasetReference":{"projectId":"e2e-project","datasetId":"sales"}}]}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Access Denied: Project e2e-project","status":"PERMISSION_DENIED"}}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("BIGQUERY_EMULATOR_HOST", server.URL)

	source := &Source{connectTimeout: 5 * time.Second}
	result, err := source.Discover(t.Context(), pluginsdk.RawConfig{
		"project_id":              "e2e-project",
		"use_default_credentials": true,
	})

	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), "listing datasets")
}

// fakeProject serves one dataset, sales, holding one table, orders; tables and table answer the table listing and the table's metadata.
func fakeProject(t *testing.T, tables, table http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/projects/e2e-project/datasets"):
			_, _ = w.Write([]byte(`{"datasets":[{"id":"e2e-project:sales","datasetReference":{"projectId":"e2e-project","datasetId":"sales"}}]}`))
		case strings.HasSuffix(r.URL.Path, "/datasets/sales"):
			_, _ = w.Write([]byte(`{"id":"e2e-project:sales","datasetReference":{"projectId":"e2e-project","datasetId":"sales"},"location":"EU","creationTime":"1700000000000","lastModifiedTime":"1700000000000"}`))
		case strings.HasSuffix(r.URL.Path, "/datasets/sales/tables"):
			tables(w, r)
		case strings.HasSuffix(r.URL.Path, "/datasets/sales/tables/orders"):
			table(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("BIGQUERY_EMULATOR_HOST", server.URL)
}

func listOrders(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(`{"tables":[{"id":"e2e-project:sales.orders","tableReference":{"projectId":"e2e-project","datasetId":"sales","tableId":"orders"},"type":"TABLE"}]}`))
}

func ordersTable(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(`{"id":"e2e-project:sales.orders","tableReference":{"projectId":"e2e-project","datasetId":"sales","tableId":"orders"},"type":"TABLE","creationTime":"1700000000000","lastModifiedTime":"1700000000000","schema":{"fields":[{"name":"id","type":"INTEGER"}]}}`))
}

func refuse(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":{"code":` + strconv.Itoa(code) + `,"message":"refused"}}`))
	}
}

func discoverProject(ctx context.Context) (*pluginsdk.DiscoveryResult, error) {
	source := &Source{connectTimeout: 5 * time.Second}
	return source.Discover(ctx, pluginsdk.RawConfig{"project_id": "e2e-project", "use_default_credentials": true})
}

// The fake's happy path catalogues sales and orders, so the failure tests below fail on the refused call alone.
func TestDiscover_FakeProjectCataloguesTheTable(t *testing.T) {
	fakeProject(t, listOrders, ordersTable)

	result, err := discoverProject(t.Context())
	require.NoError(t, err)
	var names []string
	for _, asset := range result.Assets {
		names = append(names, *asset.Name)
	}
	require.Contains(t, names, "orders")
}

// A dataset whose tables cannot be listed fails the run, because its tables would otherwise be withdrawn.
func TestDiscover_TableListingFailureFailsTheRun(t *testing.T) {
	fakeProject(t, refuse(http.StatusForbidden), ordersTable)

	_, err := discoverProject(t.Context())
	require.Error(t, err)
	require.Contains(t, err.Error(), "listing tables in dataset sales")
}

// A table whose metadata cannot be read fails the run, because the table would otherwise be withdrawn.
func TestDiscover_TableMetadataFailureFailsTheRun(t *testing.T) {
	fakeProject(t, listOrders, refuse(http.StatusForbidden))

	_, err := discoverProject(t.Context())
	require.Error(t, err)
	require.Contains(t, err.Error(), "orders")
}

// A table deleted between the listing and the metadata read is gone, so it is left out and the run goes on.
func TestDiscover_TableDeletedMidRunIsLeftOut(t *testing.T) {
	fakeProject(t, listOrders, refuse(http.StatusNotFound))

	result, err := discoverProject(t.Context())
	require.NoError(t, err)
	for _, asset := range result.Assets {
		require.NotEqual(t, "orders", *asset.Name)
	}
}

// A deadline that expires while tables are being listed fails the run rather than ending it with what was read so far.
func TestDiscover_DeadlineDuringTheTableWalkFailsTheRun(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		listOrders(w, r)
	}
	fakeProject(t, slow, ordersTable)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := discoverProject(ctx)
	require.Error(t, err)
}
