package kestra

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDataLineage(t *testing.T) {
	cases := []struct {
		name string
		task map[string]any
		want []dataRef
	}{
		{"postgres batch, qualified", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Batch", "url": "jdbc:postgresql://PG:5433/shop?ssl=true", "table": "sales.orders"},
			[]dataRef{{MRN: "mrn://asset/table/postgresql@host=pg:5433/shop.sales.orders", Write: true}}},
		{"postgres copy in, default schema and port", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.CopyIn", "url": "jdbc:postgresql://pg/shop", "table": "orders"},
			[]dataRef{{MRN: "mrn://asset/table/postgresql@host=pg:5432/shop.public.orders", Write: true}}},
		{"postgres copy out reads", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.CopyOut", "url": "jdbc:postgresql://pg:5432/shop", "table": "public.orders"},
			[]dataRef{{MRN: "mrn://asset/table/postgresql@host=pg:5432/shop.public.orders"}}},
		{"copy out with a query names no table", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.CopyOut", "url": "jdbc:postgresql://pg:5432/shop", "sql": "COPY (SELECT 1) TO STDOUT"}, nil},
		{"templated table", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Batch", "url": "jdbc:postgresql://pg:5432/shop", "table": "{{ inputs.table }}"}, nil},
		{"templated url", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Batch", "url": "{{ secret('PG_URL') }}", "table": "orders"}, nil},
		{"quoted identifier", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Batch", "url": "jdbc:postgresql://pg:5432/shop", "table": `"odd.name"`}, nil},
		{"three-part name", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Batch", "url": "jdbc:postgresql://pg:5432/shop", "table": "a.b.c"}, nil},
		{"several hosts", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Batch", "url": "jdbc:postgresql://pg1:5432,pg2:5432/shop", "table": "orders"}, nil},
		{"query is never parsed", map[string]any{"type": "io.kestra.plugin.jdbc.postgresql.Query", "url": "jdbc:postgresql://pg:5432/shop", "sql": "INSERT INTO orders SELECT 1"}, nil},
		{"mysql batch", map[string]any{"type": "io.kestra.plugin.jdbc.mysql.Batch", "url": "jdbc:mysql://my:3306/shop", "table": "orders"},
			[]dataRef{{MRN: "mrn://asset/table/mysql@host=my:3306/shop.orders", Write: true}}},
		{"mysql batch, other database", map[string]any{"type": "io.kestra.plugin.jdbc.mysql.Batch", "url": "jdbc:mysql://my/shop", "table": "crm.leads"},
			[]dataRef{{MRN: "mrn://asset/table/mysql@host=my:3306/crm.leads", Write: true}}},
		{"s3 upload", map[string]any{"type": "io.kestra.plugin.aws.s3.Upload", "bucket": "raw-data", "key": "x"},
			[]dataRef{{MRN: "mrn://asset/bucket/s3/raw-data", Write: true}}},
		{"s3 download from minio", map[string]any{"type": "io.kestra.plugin.aws.s3.Download", "bucket": "raw", "endpointOverride": "http://MinIO:9000"},
			[]dataRef{{MRN: "mrn://asset/bucket/s3@host=minio:9000/raw"}}},
		{"s3 templated endpoint", map[string]any{"type": "io.kestra.plugin.aws.s3.Download", "bucket": "raw", "endpointOverride": "{{ vars.e }}"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.task["id"] = "t"
			f := flow{Tasks: []map[string]any{tc.task}}
			assert.Equal(t, tc.want, dataLineage(f, flowTasks(f)))
		})
	}
}

func TestPluginDefaults(t *testing.T) {
	f := flow{
		PluginDefaults: []map[string]any{
			{"type": "io.kestra.plugin.jdbc.postgresql", "values": map[string]any{"url": "jdbc:postgresql://pg:5432/shop", "table": "ignored"}},
			{"type": "io.kestra.plugin.jdbc.mysql", "values": map[string]any{"url": "jdbc:mysql://my:3306/x"}},
		},
		Tasks: []map[string]any{{"id": "w", "type": "io.kestra.plugin.jdbc.postgresql.Batch", "table": "orders"}},
	}
	assert.Equal(t, []dataRef{{MRN: "mrn://asset/table/postgresql@host=pg:5432/shop.public.orders", Write: true}}, dataLineage(f, flowTasks(f)))
}

func TestFlowDependencies(t *testing.T) {
	f := flow{
		Tasks: []map[string]any{
			{"id": "if", "type": "io.kestra.plugin.core.flow.If", "condition": "true",
				"then": []any{map[string]any{"id": "a", "type": "io.kestra.plugin.core.flow.Subflow", "namespace": "n", "flowId": "child"}},
				"else": []any{map[string]any{"id": "b", "type": "io.kestra.plugin.core.flow.ForEachItem", "namespace": "n", "flowId": "each"}}},
			{"id": "switch", "type": "io.kestra.plugin.core.flow.Switch", "value": "x",
				"cases": map[string]any{"x": []any{map[string]any{"id": "c", "type": "io.kestra.core.tasks.flows.Flow", "namespace": "n", "flowId": "legacy"}}}},
			{"id": "again", "type": "io.kestra.plugin.core.flow.Subflow", "namespace": "n", "flowId": "child"},
			{"id": "dynamic", "type": "io.kestra.plugin.core.flow.Subflow", "namespace": "n", "flowId": "{{ inputs.f }}"},
			{"id": "runner", "type": "io.kestra.plugin.scripts.shell.Commands", "taskRunner": map[string]any{"type": "io.kestra.plugin.core.runner.Process"}},
		},
		Triggers: []map[string]any{
			{"id": "v2", "type": "io.kestra.plugin.core.trigger.Flow", "dependsOn": []any{map[string]any{"namespace": "up", "flowId": "a"}}},
			{"id": "v1", "type": "io.kestra.plugin.core.trigger.Flow", "preconditions": map[string]any{"flows": []any{map[string]any{"namespace": "up", "flowId": "b"}, map[string]any{"namespace": "up", "flowId": "a"}}}},
			{"id": "v0", "type": "io.kestra.core.models.triggers.types.Flow", "conditions": []any{
				map[string]any{"type": "io.kestra.plugin.core.condition.ExecutionFlowCondition", "namespace": "up", "flowId": "c"},
				map[string]any{"type": "io.kestra.plugin.core.condition.ExecutionStatusCondition", "in": []any{"SUCCESS"}}}},
			{"id": "cron", "type": "io.kestra.plugin.core.trigger.Schedule", "cron": "* * * * *"},
		},
	}
	tasks := flowTasks(f)
	ids := []string{}
	for _, tk := range tasks {
		ids = append(ids, tk.ID)
	}
	assert.Equal(t, []string{"if", "b", "a", "switch", "c", "again", "dynamic", "runner"}, ids, "nested tasks are found in property-name order; a task runner is not a task")
	assert.Equal(t, []flowRef{{"n", "each"}, {"n", "child"}, {"n", "legacy"}}, subflowCalls(tasks))
	assert.Equal(t, []flowRef{{"up", "a"}, {"up", "b"}, {"up", "c"}}, upstreamFlows(f))
}
