package temporal

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func discoverAt(t *testing.T, raw pluginsdk.RawConfig, now time.Time) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	config, err := loadConfig(raw)
	require.NoError(t, err)
	c, err := dial(context.Background(), config, "test")
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	return discover(context.Background(), c, config, now)
}

func with(raw pluginsdk.RawConfig, kv ...any) pluginsdk.RawConfig {
	out := pluginsdk.RawConfig{}
	for k, v := range raw {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func assetsByMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestLoadConfigDefaults(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"host_port": "temporal:7233"})
	require.NoError(t, err)
	assert.True(t, c.IncludeSchedules)
	assert.True(t, c.IncludeWorkflowTypes)
	assert.True(t, c.IncludeTaskQueues)
	assert.False(t, c.IncludeNexusEndpoints)
	assert.Equal(t, 30, c.LookbackDays)
	assert.Equal(t, 500, c.MaxWorkflowTypes)
	assert.False(t, c.useTLS())

	c, err = loadConfig(pluginsdk.RawConfig{"host_port": "temporal:7233", "include_schedules": false, "include_task_queues": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeSchedules)
	assert.False(t, c.IncludeTaskQueues)
	assert.True(t, c.IncludeWorkflowTypes)

	c, err = loadConfig(pluginsdk.RawConfig{"host_port": "acct.tmprl.cloud:7233", "api_key": "k"})
	require.NoError(t, err)
	assert.True(t, c.useTLS(), "an API key turns TLS on")
}

func TestLoadConfigRefuses(t *testing.T) {
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no address":          {},
		"no port":             {"host_port": "temporal.internal"},
		"a URL":               {"host_port": "https://temporal.internal:7233"},
		"bad namespace":       {"host_port": "t:7233", "namespaces": []any{"bad name"}},
		"bad tools namespace": {"host_port": "t:7233", "tools": map[string]any{"namespaces": []any{"a/b"}}},
		"cert without key":    {"host_port": "t:7233", "client_certificate": "x"},
		"key in plain text":   {"host_port": "t:7233", "api_key": "k", "tls": false},
		"bad CA":              {"host_port": "t:7233", "tls": true, "ca_certificate": "not a pem"},
		"lookback too long":   {"host_port": "t:7233", "workflow_lookback_days": 1000},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(raw)
			assert.Error(t, err)
		})
	}
}

func TestDiscover(t *testing.T) {
	f, now := seeded()
	raw := with(f.start(t), "namespaces", []any{"orders"}, "include_nexus_endpoints", true, "zone", "prod")
	r, err := discoverAt(t, raw, now)
	require.NoError(t, err)

	m := func(kind, path string) string { return "mrn://asset/" + kind + "/temporal@prod/" + path }
	ns, sched := m("namespace", "orders"), m("schedule", "orders.nightly")
	etl, inv := m("workflow", "orders.ordersetl"), m("workflow", "orders.invoice's-sync")
	got := assetsByMRN(r)

	require.Contains(t, got, ns)
	assert.Equal(t, "The orders namespace", *got[ns].Description)
	assert.Equal(t, map[string]any{
		"namespace_id": "id-orders", "state": "registered", "retention": "7d", "owner_email": "team@example.com",
		"history_archival": "enabled", "visibility_archival": "disabled", "global": false,
	}, got[ns].Metadata)

	require.Contains(t, got, sched)
	assert.Equal(t, map[string]any{
		"namespace": "orders", "schedule_id": "nightly", "paused": false, "overlap_policy": "buffer_one", "pause_on_failure": false,
		"spec": []string{"0 6 * * *"}, "catchup_window": "1h", "created_at": "2026-03-01T12:00:00Z",
		"workflow_type": "OrdersETL", "workflow_id": "OrdersETL-scheduled", "task_queue": "etl",
	}, got[sched].Metadata)

	// The running execution counts although it started before the lookback; the closed one outside it does not.
	require.Contains(t, got, etl)
	assert.Equal(t, map[string]any{"namespace": "orders", "workflow_type": "OrdersETL", "task_queues": []string{"etl", "etl-backfill"}}, got[etl].Metadata)
	require.Contains(t, got, inv)
	assert.Equal(t, "Invoice's Sync", *got[inv].Name)
	assert.NotContains(t, got, m("workflow", "orders.retired"))
	assert.NotContains(t, got, m("task-queue", "orders.old"))

	ep := m("nexus-endpoint", "payments")
	require.Contains(t, got, ep)
	assert.Equal(t, "Takes card payments", *got[ep].Description)
	assert.Equal(t, map[string]any{"endpoint_id": "ep-1", "target_namespace": "orders", "target_task_queue": "payments"}, got[ep].Metadata)

	for _, q := range []string{"etl", "etl-backfill", "billing", "payments"} {
		assert.Contains(t, got, m("task-queue", "orders."+q))
	}
	assert.Len(t, r.Assets, 9)

	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: ns, Target: sched, Type: "CONTAINS"},
		{Source: ns, Target: etl, Type: "CONTAINS"},
		{Source: ns, Target: inv, Type: "CONTAINS"},
		{Source: ns, Target: m("task-queue", "orders.etl"), Type: "CONTAINS"},
		{Source: ns, Target: m("task-queue", "orders.etl-backfill"), Type: "CONTAINS"},
		{Source: ns, Target: m("task-queue", "orders.billing"), Type: "CONTAINS"},
		{Source: ns, Target: m("task-queue", "orders.payments"), Type: "CONTAINS"},
		{Source: sched, Target: etl, Type: "TRIGGERS"},
		{Source: m("task-queue", "orders.etl"), Target: etl, Type: "DEPENDS_ON"},
		{Source: m("task-queue", "orders.etl-backfill"), Target: etl, Type: "DEPENDS_ON"},
		{Source: m("task-queue", "orders.billing"), Target: inv, Type: "DEPENDS_ON"},
		{Source: m("task-queue", "orders.payments"), Target: ep, Type: "DEPENDS_ON"},
	}, r.Lineage)

	assert.Equal(t, []pluginsdk.ZoneBinding{{Provider: "Temporal", Host: raw["host_port"].(string), Zone: "prod"}}, r.ZoneBindings)
	assert.Contains(t, f.queries, `(StartTime >= '2026-11-20T12:00:00Z' OR ExecutionStatus = 'Running') AND WorkflowType != 'OrdersETL' AND WorkflowType != 'Invoice\'s Sync'`)

	// Every namespaced call names its namespace, as Temporal Cloud's shared endpoints route by it; only the one cluster-wide Nexus listing has none.
	without := 0
	for _, h := range f.headers {
		if len(h["temporal-namespace"]) == 0 {
			without++
		}
	}
	assert.Equal(t, 1, without)

	// A second run over the same server gives the same result.
	again, err := discoverAt(t, raw, now.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, mrns(r), mrns(again))
	assert.Equal(t, r.Lineage, again.Lineage)
}

func mrns(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range r.Assets {
		out = append(out, *a.MRN)
	}
	return out
}

func TestDiscoverIncludes(t *testing.T) {
	f, now := seeded()
	raw := with(f.start(t), "namespaces", []any{"orders"}, "include_schedules", false, "include_task_queues", false)
	r, err := discoverAt(t, raw, now)
	require.NoError(t, err)
	for _, a := range r.Assets {
		assert.NotEqual(t, scheduleType, a.Type)
		assert.NotEqual(t, taskQueueType, a.Type)
		assert.NotEqual(t, nexusEndpointType, a.Type, "Nexus endpoints are off by default")
	}
	for _, e := range r.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
}

func TestDiscoverListsNamespaces(t *testing.T) {
	f, now := seeded()
	f.namespaces = append(f.namespaces,
		namespaceResp(systemNamespace, enumspb.NAMESPACE_STATE_REGISTERED),
		namespaceResp("gone", enumspb.NAMESPACE_STATE_DELETED),
		namespaceResp("billing", enumspb.NAMESPACE_STATE_REGISTERED),
	)
	r, err := discoverAt(t, f.start(t), now)
	require.NoError(t, err)
	got := assetsByMRN(r)
	assert.Contains(t, got, "mrn://asset/namespace/temporal/orders")
	assert.Contains(t, got, "mrn://asset/namespace/temporal/billing", "the second page is read")
	assert.NotContains(t, got, "mrn://asset/namespace/temporal/temporal-system")
	assert.NotContains(t, got, "mrn://asset/namespace/temporal/gone")
}

func TestDiscoverFailsOnPartialReads(t *testing.T) {
	t.Run("schedule describe refused", func(t *testing.T) {
		f, now := seeded()
		f.failDescribe = codes.PermissionDenied
		_, err := discoverAt(t, with(f.start(t), "namespaces", []any{"orders"}), now)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Contains(t, err.Error(), "nightly")
	})
	t.Run("unknown namespace", func(t *testing.T) {
		f, now := seeded()
		_, err := discoverAt(t, with(f.start(t), "namespaces", []any{"missing"}), now)
		assert.Equal(t, codes.NotFound, status.Code(err))
	})
	t.Run("nexus refused", func(t *testing.T) {
		f, now := seeded()
		f.nexusErr = status.Error(codes.Unimplemented, "nexus is not enabled")
		_, err := discoverAt(t, with(f.start(t), "namespaces", []any{"orders"}, "include_nexus_endpoints", true), now)
		assert.Equal(t, codes.Unimplemented, status.Code(err))
	})
	t.Run("too many workflow types", func(t *testing.T) {
		f, now := seeded()
		_, err := discoverAt(t, with(f.start(t), "namespaces", []any{"orders"}, "max_workflow_types", 1), now)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "more than 1")
	})
	t.Run("server ignores exclusions", func(t *testing.T) {
		f, now := seeded()
		f.ignoreExclusions = true
		_, err := discoverAt(t, with(f.start(t), "namespaces", []any{"orders"}), now)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "although the query excluded it")
	})
	t.Run("names that differ only in case", func(t *testing.T) {
		f, now := seeded()
		f.execs["orders"] = append(f.execs["orders"], fakeExec{id: "x", run: "rx", wfType: "ordersetl", queue: "etl", status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, start: now})
		_, err := discoverAt(t, with(f.start(t), "namespaces", []any{"orders"}), now)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "same MRN")
	})
}

func TestDiscoverSkipsScheduleGoneAfterListing(t *testing.T) {
	f, now := seeded()
	f.listOnly = []string{"deleted-meanwhile"}
	r, err := discoverAt(t, with(f.start(t), "namespaces", []any{"orders"}), now)
	require.NoError(t, err)
	assert.NotContains(t, assetsByMRN(r), "mrn://asset/schedule/temporal/orders.deleted-meanwhile")
}

func TestCallCarriesCredentials(t *testing.T) {
	c := &client{apiKey: "secret"}
	ctx, cancel := c.call(context.Background(), "orders.acct")
	defer cancel()
	md, ok := metadata.FromOutgoingContext(ctx)
	require.True(t, ok)
	assert.Equal(t, []string{"Bearer secret"}, md.Get("authorization"))
	assert.Equal(t, []string{"orders.acct"}, md.Get("temporal-namespace"))
	_, hasDeadline := ctx.Deadline()
	assert.True(t, hasDeadline)
}

func TestMetaAndSpec(t *testing.T) {
	meta := Meta()
	require.NoError(t, pluginsdk.ValidateConfigSpec(meta.ConfigSpec))
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
}
