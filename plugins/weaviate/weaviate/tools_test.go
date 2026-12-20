package weaviate

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func toolsConfig(f *fakeWeaviate) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"collections": []any{"author", "Ticket"}, "aliases": []any{"Writers"}}})
}

func code(err error) codes.Code {
	st, _ := status.FromError(err)
	return st.Code()
}

// run plans a write and executes it with the plan's precondition.
func run(t *testing.T, s *Source, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	req.Origin = "task_run:1"
	p, err := s.PlanTool(context.Background(), raw, req)
	require.NoError(t, err)
	req.Precondition = p.Precondition
	r, err := s.ExecuteTool(context.Background(), raw, req)
	require.NoError(t, err)
	return p, r
}

func TestShardReadOnlyAndUndo(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	raw := toolsConfig(f)
	p, r := run(t, s, raw, pluginsdk.ToolRequest{Tool: toolShardReadOnly, Params: map[string]any{"collection": "Author", "shard": "s1"}})
	assert.Equal(t, "shard/Author/s1", p.Target)
	assert.Equal(t, "- status: READY\n+ status: READONLY\n", p.Diff)
	assert.Equal(t, "READONLY", f.shards["Author"][0].Status)
	require.NotNil(t, r.Undo)
	assert.Equal(t, toolShardReady, r.Undo.Tool)

	// Doing it again is refused: the shard is no longer READY.
	_, err := s.PlanTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolShardReadOnly, Params: map[string]any{"collection": "Author", "shard": "s1"}})
	assert.Equal(t, codes.FailedPrecondition, code(err))

	run(t, s, raw, *r.Undo)
	assert.Equal(t, "READY", f.shards["Author"][0].Status)
}

func TestStalePrecondition(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	raw := toolsConfig(f)
	req := pluginsdk.ToolRequest{Tool: toolShardReadOnly, Origin: "task_run:1", Params: map[string]any{"collection": "Author", "shard": "s2"}}
	p, err := s.PlanTool(context.Background(), raw, req)
	require.NoError(t, err)
	// Weaviate makes the shard read-only by itself between plan and execute.
	f.shards["Author"][1].Status = "READONLY"
	req.Precondition = p.Precondition
	_, err = s.ExecuteTool(context.Background(), raw, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.writes)
}

func TestWritesNeedTheToolsConfig(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	for _, req := range []pluginsdk.ToolRequest{
		{Tool: toolShardReadOnly, Params: map[string]any{"collection": "Article", "shard": "a1"}},
		{Tool: toolCreateBackup, Params: map[string]any{"collection": "Article"}},
		{Tool: toolSwitchAlias, Params: map[string]any{"alias": "Other", "collection": "Author"}},
	} {
		_, err := s.PlanTool(context.Background(), toolsConfig(f), req)
		assert.Equal(t, codes.PermissionDenied, code(err), req.Tool)
	}
	// With no tools config, nothing may be changed.
	_, err := s.PlanTool(context.Background(), f.config(nil), pluginsdk.ToolRequest{Tool: toolShardReadOnly, Params: map[string]any{"collection": "Author", "shard": "s1"}})
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.writes)
}

func TestShardToolsRefuseMultiTenant(t *testing.T) {
	f := newFake(t)
	f.seed()
	_, err := (&Source{}).PlanTool(context.Background(), toolsConfig(f), pluginsdk.ToolRequest{Tool: toolShardReadOnly, Params: map[string]any{"collection": "Ticket", "shard": "acme"}})
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "deactivate_tenant")
}

func TestTenantActivity(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	raw := toolsConfig(f)
	_, r := run(t, s, raw, pluginsdk.ToolRequest{Tool: toolDeactivateTenant, Params: map[string]any{"collection": "Ticket", "tenant": "acme"}})
	assert.Equal(t, "COLD", f.tenants["Ticket"][1].ActivityStatus)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolActivateTenant, Params: map[string]any{"collection": "Ticket", "tenant": "acme"}}, r.Undo)
	run(t, s, raw, *r.Undo)
	assert.Equal(t, "HOT", f.tenants["Ticket"][1].ActivityStatus)

	_, err := s.PlanTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolActivateTenant, Params: map[string]any{"collection": "Ticket", "tenant": "acme"}})
	assert.Equal(t, codes.FailedPrecondition, code(err))
	f.tenants["Ticket"][0].ActivityStatus = "FROZEN"
	_, err = s.PlanTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolActivateTenant, Params: map[string]any{"collection": "Ticket", "tenant": "globex"}})
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolDeactivateTenant, Params: map[string]any{"collection": "Author", "tenant": "x"}})
	assert.Contains(t, err.Error(), "not multi-tenant")
}

func TestSwitchAlias(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	raw := toolsConfig(f)
	p, r := run(t, s, raw, pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": "Writers", "collection": "Article"}})
	assert.Equal(t, "- collection: Author\n+ collection: Article\n", p.Diff)
	assert.Equal(t, "Article", f.aliases[0].Class)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": "Writers", "collection": "Author"}}, r.Undo)
	run(t, s, raw, *r.Undo)
	assert.Equal(t, "Author", f.aliases[0].Class)

	_, err := s.PlanTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": "Writers", "collection": "Author"}})
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), raw, pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": "Writers", "collection": "Missing"}})
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestCreateBackup(t *testing.T) {
	f := newFake(t)
	f.seed()
	s := &Source{}
	raw := toolsConfig(f)
	req := pluginsdk.ToolRequest{Tool: toolCreateBackup, Origin: "task_run:1", Params: map[string]any{"collection": "Author"}}

	// No backup module: refused, saying why.
	_, err := s.PlanTool(context.Background(), raw, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "no backup module")

	f.modules = []string{"backup-filesystem", "backup-s3"}
	_, err = s.PlanTool(context.Background(), raw, req)
	assert.Contains(t, err.Error(), "tools.backup_backend")

	f.modules = []string{"backup-filesystem", "text2vec-openai"}
	f.backups["filesystem"] = []backupStatus{{ID: "nightly", Status: "STARTED"}}
	_, err = s.PlanTool(context.Background(), raw, req)
	assert.Contains(t, err.Error(), "still running")

	f.backups["filesystem"][0].Status = "SUCCESS"
	p, r := run(t, s, raw, req)
	id := backupID("task_run:1", "Author")
	assert.Equal(t, "marmot-author-"+id[len(id)-12:], id)
	assert.JSONEq(t, `{"backup_id":"`+id+`","backend":"filesystem"}`, string(p.After))
	assert.JSONEq(t, `{"backup_id":"`+id+`","backend":"filesystem","status":"SUCCESS"}`, string(r.After))
	assert.Empty(t, r.Warnings)
	assert.Contains(t, f.writes, `POST /backups/filesystem {"id":"`+id+`","include":["Author"]}`)

	// The same task run asking again finds its own backup rather than taking a second.
	_, err = s.PlanTool(context.Background(), raw, req)
	assert.Contains(t, err.Error(), "already took backup")
}

func TestCollectionStatus(t *testing.T) {
	f := newFake(t)
	f.seed()
	r, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), pluginsdk.ToolRequest{Tool: toolCollectionStatus, Params: map[string]any{"collection": "Author"}})
	require.NoError(t, err)
	assert.True(t, r.Untrusted)
	assert.JSONEq(t, `{"collection":"Author","multi_tenancy":false,"object_count":7,
		"nodes":[{"name":"node1","status":"HEALTHY","version":"1.41.3"}],
		"shards":[{"name":"s1","status":"READY","node":"node1","object_count":3,"vector_indexing_status":"READY","vector_queue_size":0},
			{"name":"s2","status":"READY","node":"node1","object_count":4,"vector_indexing_status":"INDEXING","vector_queue_size":0}]}`, string(r.Output))
}

func TestCountObjects(t *testing.T) {
	tests := []struct {
		name    string
		params  map[string]any
		query   string
		wantErr string
	}{
		{"all", map[string]any{"collection": "Author"}, `{ Aggregate { Author { meta { count } } } }`, ""},
		{"int", map[string]any{"collection": "Author", "property": "age", "operator": "GreaterThan", "value": "40"},
			`{ Aggregate { Author(where: {path: ["age"], operator: GreaterThan, valueInt: 40}) { meta { count } } } }`, ""},
		{"text escaped", map[string]any{"collection": "author", "property": "name", "operator": "Equal", "value": `a" } } { x`},
			`{ Aggregate { Author(where: {path: ["name"], operator: Equal, valueText: "a\" } } { x"}) { meta { count } } } }`, ""},
		{"like", map[string]any{"collection": "Article", "property": "title", "operator": "Like", "value": "Hel*"},
			`{ Aggregate { Article(where: {path: ["title"], operator: Like, valueText: "Hel*"}) { meta { count } } } }`, ""},
		{"date", map[string]any{"collection": "Article", "property": "published", "operator": "LessThan", "value": "2024-01-02T00:00:00Z"},
			`{ Aggregate { Article(where: {path: ["published"], operator: LessThan, valueDate: "2024-01-02T00:00:00Z"}) { meta { count } } } }`, ""},
		{"is null", map[string]any{"collection": "Article", "property": "title", "operator": "IsNull"},
			`{ Aggregate { Article(where: {path: ["title"], operator: IsNull, valueBoolean: true}) { meta { count } } } }`, ""},
		{"tenant", map[string]any{"collection": "Ticket", "tenant": "acme"}, `{ Aggregate { Ticket(tenant: "acme") { meta { count } } } }`, ""},
		{"tenant missing", map[string]any{"collection": "Ticket"}, "", "name a tenant"},
		{"tenant on plain collection", map[string]any{"collection": "Author", "tenant": "acme"}, "", "takes no tenant"},
		{"not an int", map[string]any{"collection": "Author", "property": "age", "operator": "Equal", "value": "x"}, "", "not an integer"},
		{"like on int", map[string]any{"collection": "Author", "property": "age", "operator": "Like", "value": "1"}, "", "Like only works on text"},
		{"ordered boolean", map[string]any{"collection": "Article", "property": "featured", "operator": "GreaterThan", "value": "true"}, "", "only takes Equal"},
		{"bad date", map[string]any{"collection": "Article", "property": "published", "operator": "Equal", "value": "yesterday"}, "", "RFC 3339"},
		{"reference", map[string]any{"collection": "Article", "property": "writtenBy", "operator": "Equal", "value": "x"}, "", "cross-reference"},
		{"object", map[string]any{"collection": "Article", "property": "meta", "operator": "Equal", "value": "x"}, "", "cannot filter"},
		{"unknown property", map[string]any{"collection": "Author", "property": "nope", "operator": "Equal", "value": "x"}, "", "no property"},
		{"no operator", map[string]any{"collection": "Author", "property": "age"}, "", "needs an operator"},
		{"no value", map[string]any{"collection": "Author", "property": "age", "operator": "Equal"}, "", "needs a value"},
		{"value without property", map[string]any{"collection": "Author", "value": "1"}, "", "need a property"},
		{"unknown collection", map[string]any{"collection": "Nope"}, "", "no collection"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.seed()
			r, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), pluginsdk.ToolRequest{Tool: toolCountObjects, Params: tt.params})
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, f.queries)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{tt.query}, f.queries)
			var out map[string]any
			require.NoError(t, json.Unmarshal(r.Output, &out))
			assert.Equal(t, float64(7), out["count"])
		})
	}
}
