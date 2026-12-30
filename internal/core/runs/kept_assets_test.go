package runs

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Somebody deletes a pipeline and keeps its assets. No run of another pipeline may delete them, since a run can't tell what is gone from what it no longer sees: its login lost a right, its filter or host changed, or its plugin sends only what is in use or recent. Letting such a run delete them was tried and dropped for that reason. These tests are by two people who did not build it.

const (
	living = "schedule:" + keptPipeline
	gone   = "schedule:" + gonePipeline
)

// drop deletes the pipeline "gone" the way a person does who keeps its assets.
func drop(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	require.NoError(t, NewScheduleService(NewSchedulePostgresRepository(db)).DeleteSchedule(t.Context(), gonePipeline))
}

const ordersTopic = "mrn://asset/topic/kafka/orders"

// sendsWith runs a pipeline of any plugin with a config.
func (e *attachEnv) sendsWith(t *testing.T, owner, name, source string, config plugin.RawPluginConfig, assets ...CreateAssetInput) *ProcessAssetsResponse {
	t.Helper()
	run, err := e.service.StartRunAs(t.Context(), name, source, "tester", owner, config)
	require.NoError(t, err)
	r, err := e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, assets, nil, nil, nil, nil, name, source)
	require.NoError(t, err)
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return r
}

func (e *attachEnv) sendsAs(t *testing.T, owner, name, source string, assets ...CreateAssetInput) *ProcessAssetsResponse {
	t.Helper()
	return e.sendsWith(t, owner, name, source, plugin.RawPluginConfig{}, assets...)
}

func another() CreateAssetInput {
	in, mrn := says("another table", nil), newTable
	in.MRN, in.Name = &mrn, "new"
	return in
}

// Kafka Connect and NiFi rank as high as Kafka and send a topic for as long as one of their flows uses it, so a flow that is gone says nothing about the topic, which the person who deleted the Kafka pipeline chose to keep.
func TestATopicOfADeletedKafkaPipelineStaysWhenNoConnectorUsesItAnyMore(t *testing.T) {
	t.Parallel()
	for _, other := range []string{"kafkaconnect", "nifi"} {
		t.Run(other, func(t *testing.T) {
			e, db := newScheduledEnv(t)
			text := "Every order, one message each"
			topic := linkedAsset(ordersTopic, "Topic", "Kafka", map[string]interface{}{"partitions": 12})
			topic.Description = &text
			e.sendsAs(t, "schedule:"+gonePipeline, "gone", "kafka", topic)
			e.sendsAs(t, "schedule:"+keptPipeline, "kept", other, linkedAsset(ordersTopic, "Topic", "Kafka", map[string]interface{}{"producers": "shop"}))
			_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
			require.NoError(t, err)
			e.sendsAs(t, "schedule:"+keptPipeline, "kept", other, linkedAsset("mrn://asset/pipeline/kafkaconnect/other", "Pipeline", "Kafka Connect", nil))
			now := e.find(t, ordersTopic)
			require.NotNil(t, now, "the topic is still there, only the connector is gone")
			assert.Equal(t, text, *now.Description)
		})
	}
}

// The living pipeline is told to leave the table out, by its filter, or to read another server, which says nothing about the table.
func TestATableStaysWhenThePipelineIsToldToLeaveItOut(t *testing.T) {
	t.Parallel()
	for name, narrowed := range map[string]plugin.RawPluginConfig{
		"a filter":     {"host": "db", "filter": map[string]any{"exclude": []any{"^orders$"}}},
		"another host": {"host": "db2"},
	} {
		t.Run(name, func(t *testing.T) {
			e, db := newScheduledEnv(t)
			e.sendsWith(t, gone, "gone", "postgresql", plugin.RawPluginConfig{"host": "db"}, says("B", nil))
			e.sendsWith(t, living, "kept", "postgresql", plugin.RawPluginConfig{"host": "db"}, says("A", nil), another())
			drop(t, db)
			e.sendsWith(t, living, "kept", "postgresql", narrowed, another())
			assert.NotNil(t, e.find(t, warehouseOrders), "the table was not dropped, the pipeline no longer looks for it")
		})
	}
}

// Two clusters without a zone share the MRN of a topic they both have. One that no longer has it says nothing about the other's.
func TestATopicOfAnotherClusterStays(t *testing.T) {
	t.Parallel()
	e, db := newScheduledEnv(t)
	other := "mrn://asset/topic/kafka/other"
	eu, us := plugin.RawPluginConfig{"bootstrap_servers": "eu:9092"}, plugin.RawPluginConfig{"bootstrap_servers": "us:9092"}
	e.sendsWith(t, gone, "us", "kafka", us, linkedAsset(ordersTopic, "Topic", "Kafka", map[string]any{"partitions": 12}))
	e.sendsWith(t, living, "eu", "kafka", eu, linkedAsset(ordersTopic, "Topic", "Kafka", map[string]any{"partitions": 3}), linkedAsset(other, "Topic", "Kafka", nil))
	drop(t, db)
	e.sendsWith(t, living, "eu", "kafka", eu, linkedAsset(other, "Topic", "Kafka", nil))
	assert.NotNil(t, e.find(t, ordersTopic), "the US cluster still has it")
}

// The Temporal plugin sends a workflow type only while it ran within the lookback, 30 days by default, so one that runs each quarter is not found in between.
func TestAWorkflowTypeThatDidNotRunLatelyStays(t *testing.T) {
	t.Parallel()
	e, db := newScheduledEnv(t)
	quarter, daily := "mrn://asset/workflow/temporal/default.quarterclose", "mrn://asset/workflow/temporal/default.daily"
	both := []CreateAssetInput{linkedAsset(quarter, "Workflow", "Temporal", nil), linkedAsset(daily, "Workflow", "Temporal", nil)}
	e.sendsWith(t, gone, "gone", "temporal", plugin.RawPluginConfig{"workflow_lookback_days": 365}, both...)
	e.sendsWith(t, living, "kept", "temporal", nil, both...)
	drop(t, db)
	e.sendsWith(t, living, "kept", "temporal", nil, both[1])
	assert.NotNil(t, e.find(t, quarter), "it is still there and runs again next quarter")
}

// A mention in an OpenLineage event keeps the asset, but the deleted pipeline's words are what it was kept for.
func TestATableOnlyAnEventMentionsKeepsWhatADeletedPipelineSaid(t *testing.T) {
	t.Parallel()
	e, db := newScheduledEnv(t)
	e.sends(t, living, "kept", says("A", nil))
	e.sends(t, gone, "gone", says("B", nil))
	_, err := e.assets.Contribute(t.Context(), e.find(t, warehouseOrders).ID, "openlineage", asset.RoleReference, asset.ContributionFields{Type: "Table", Providers: []string{"PostgreSQL"}}, true)
	require.NoError(t, err)
	drop(t, db)
	r := e.sendsAs(t, living, "kept", "postgresql", another())
	now := e.find(t, warehouseOrders)
	require.NotNil(t, now)
	t.Log("writers", e.writers(t, now), "withdrawn", r.StaleContributionsWithdrawn, "metadata", now.Metadata, "stub", now.IsStub)
	require.NotNil(t, now.Description)
	assert.Equal(t, "B", *now.Description)
}

// What anybody but a deleted pipeline says keeps the asset, and the words of the deleted one with it.
func TestAnyOtherSourceKeepsWhatADeletedPipelineSaid(t *testing.T) {
	t.Parallel()
	typed := asset.ContributionFields{Type: "Table", Providers: []string{"PostgreSQL"}}
	for name, tc := range map[string]struct{ writer, role string }{
		"terraform":                {"api:service_account:00000000-0000-0000-0000-000000000009", asset.RoleManual},
		"a person through the API": {"api:user:00000000-0000-0000-0000-000000000001", asset.RoleManual},
		"openlineage":              {"openlineage", asset.RoleFederated},
		"before contributions":     {"legacy", asset.RoleNative},
		"a CLI run":                {"run:cli/postgresql#user:00000000-0000-0000-0000-000000000001", asset.RoleNative},
		"dbt":                      {"run:dbt/dbt#schedule:00000000-0000-0000-0000-0000000000ee", asset.RoleFederated},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, db := newScheduledEnv(t)
			e.sends(t, gone, "gone", says("B", nil))
			e.sends(t, living, "kept", says("A", nil))
			_, err := e.assets.Contribute(t.Context(), e.find(t, warehouseOrders).ID, tc.writer, tc.role, typed, true)
			require.NoError(t, err)
			drop(t, db)
			e.sendsAs(t, living, "kept", "postgresql", another())
			now := e.find(t, warehouseOrders)
			require.NotNil(t, now)
			assert.ElementsMatch(t, []string{tc.writer, "run:gone/postgresql#" + gone}, e.writers(t, now))
			assert.Equal(t, "B", *now.Description)
		})
	}
}

// A pipeline made anew under the name of a deleted one hasn't seen the table itself, so it says nothing about it.
func TestAPipelineMadeAnewDoesNotRemoveWhatItNeverFound(t *testing.T) {
	t.Parallel()
	e, db := newScheduledEnv(t)
	e.sends(t, gone, "gone", says("B", nil))
	drop(t, db)
	e.sendsAs(t, living, "gone", "postgresql", another())
	e.sendsAs(t, living, "gone", "postgresql", another())
	assert.NotNil(t, e.find(t, warehouseOrders))
}
