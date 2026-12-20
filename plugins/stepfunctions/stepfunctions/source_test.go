package stepfunctions

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	evtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	schtypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func orderDefinition() map[string]any {
	return map[string]any{
		"Comment": "Processes orders",
		"StartAt": "Enrich",
		"States": map[string]any{
			"Enrich":  map[string]any{"Type": "Task", "Resource": "arn:aws:lambda:us-east-1:123456789012:function:enrich", "Next": "Save"},
			"Save":    map[string]any{"Type": "Task", "Resource": "arn:aws:states:::dynamodb:putItem", "Parameters": map[string]any{"TableName": "orders"}, "Next": "Foreign"},
			"Foreign": map[string]any{"Type": "Task", "Resource": "arn:aws:states:::lambda:invoke", "Parameters": map[string]any{"FunctionName": "arn:aws:lambda:eu-west-1:123456789012:function:elsewhere"}, "Next": "Child"},
			"Child":   map[string]any{"Type": "Task", "Resource": "arn:aws:states:::states:startExecution.sync:2", "Parameters": map[string]any{"StateMachineArn": smARN("child")}, "End": true},
		},
	}
}

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), baseConfig(extra))
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func TestDiscoverStateMachine(t *testing.T) {
	f := newFake()
	f.addMachine(t, "orders", orderDefinition(), func(m *sfn.DescribeStateMachineOutput) {
		m.LoggingConfiguration = &sfntypes.LoggingConfiguration{Level: sfntypes.LogLevelError}
		m.TracingConfiguration = &sfntypes.TracingConfiguration{Enabled: true}
	})
	f.sfnTags[smARN("orders")] = []sfntypes.Tag{{Key: aws.String("team"), Value: aws.String("payments")}}

	res := discover(t, f, map[string]any{"zone": "prod", "tags_to_metadata": true})
	assets := byMRN(res)
	a, ok := assets["mrn://asset/statemachine/stepfunctions@prod/orders"]
	require.True(t, ok, "assets: %v", assets)
	assert.Equal(t, "StateMachine", a.Type)
	assert.Equal(t, []string{"StepFunctions"}, a.Providers)
	assert.Equal(t, "Processes orders", *a.Description)
	assert.Equal(t, map[string]any{
		"tag_team":               "payments",
		"state_machine_arn":      smARN("orders"),
		"type":                   "STANDARD",
		"status":                 "ACTIVE",
		"role_arn":               "arn:aws:iam::123456789012:role/sfn",
		"creation_date":          "2026-01-02T03:04:05Z",
		"logging_level":          "ERROR",
		"include_execution_data": false,
		"tracing_enabled":        true,
		"comment":                "Processes orders",
		"query_language":         "JSONPath",
		"start_at":               "Enrich",
		"state_count":            4,
		"task_count":             4,
		"state_types":            "Task: 4",
		"task_resources":         "arn:aws:lambda:us-east-1:123456789012:function:enrich, arn:aws:states:::dynamodb:putItem, arn:aws:states:::lambda:invoke, arn:aws:states:::states:startExecution.sync:2",
	}, a.Metadata)

	// The function in another region is left out; the rest link to the MRNs their own plugins build.
	sm := "mrn://asset/statemachine/stepfunctions@prod/orders"
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: sm, Target: "mrn://asset/function/lambda@prod/enrich", Type: "DEPENDS_ON"},
		{Source: sm, Target: "mrn://asset/table/dynamodb@prod/orders", Type: "PRODUCES"},
		{Source: sm, Target: "mrn://asset/statemachine/stepfunctions@prod/child", Type: "DEPENDS_ON"},
	}, res.Lineage)
}

func TestDiscoverReadEdgeAndDedupe(t *testing.T) {
	f := newFake()
	f.addMachine(t, "reader", map[string]any{"StartAt": "A", "States": map[string]any{
		"A": map[string]any{"Type": "Task", "Resource": "arn:aws:states:::dynamodb:getItem", "Parameters": map[string]any{"TableName": "customers"}, "Next": "B"},
		"B": map[string]any{"Type": "Task", "Resource": "arn:aws:states:::dynamodb:getItem", "Parameters": map[string]any{"TableName": "customers"}, "End": true},
	}})
	res := discover(t, f, nil)
	assert.Equal(t, []pluginsdk.LineageEdge{{Source: "mrn://asset/table/dynamodb/customers", Target: "mrn://asset/statemachine/stepfunctions/reader", Type: "FEEDS"}}, res.Lineage)
}

func TestDiscoverRulesAndSchedules(t *testing.T) {
	f := newFake()
	f.addMachine(t, "orders", orderDefinition())
	f.buses = []string{"default", "orders"}
	f.addRule("default", "hourly", evtypes.RuleStateEnabled, smARN("orders"), "arn:aws:lambda:us-east-1:123456789012:function:audit")
	f.addRule("orders", "on-order", evtypes.RuleStateDisabled, smARN("orders"))
	f.addRule("default", "lambda-only", evtypes.RuleStateEnabled, "arn:aws:lambda:us-east-1:123456789012:function:audit")
	f.addRule("default", "to-queue", evtypes.RuleStateEnabled, "arn:aws:sqs:us-east-1:123456789012:q")
	f.addSchedule("etl", "nightly", smARN("orders"), schtypes.ScheduleStateEnabled)
	f.addSchedule("default", "ping", "arn:aws:lambda:us-east-1:123456789012:function:audit", schtypes.ScheduleStateEnabled)

	res := discover(t, f, map[string]any{"zone": "z"})
	assets := byMRN(res)
	sm := "mrn://asset/statemachine/stepfunctions@z/orders"

	hourly, ok := assets["mrn://asset/rule/eventbridge@z/default.hourly"]
	require.True(t, ok, "assets: %v", assets)
	assert.Equal(t, map[string]any{
		"rule_arn":            "arn:aws:events:us-east-1:123456789012:rule/hourly",
		"event_bus":           "default",
		"state":               "ENABLED",
		"schedule_expression": "rate(1 hour)",
		"target_arns":         "arn:aws:lambda:us-east-1:123456789012:function:audit, " + smARN("orders"),
		"target_count":        2,
	}, hourly.Metadata)
	assert.Contains(t, assets, "mrn://asset/rule/eventbridge@z/orders.on-order")
	// Without Lambda targets, a rule or schedule that only invokes Lambda is not catalogued, and neither is one that starts neither.
	assert.NotContains(t, assets, "mrn://asset/rule/eventbridge@z/default.lambda-only")
	assert.NotContains(t, assets, "mrn://asset/rule/eventbridge@z/default.to-queue")
	assert.NotContains(t, assets, "mrn://asset/schedule/eventbridge@z/default.ping")

	nightly := assets["mrn://asset/schedule/eventbridge@z/etl.nightly"]
	require.NotNil(t, nightly.MRN)
	assert.Equal(t, "Nightly run", *nightly.Description)
	assert.Equal(t, map[string]any{
		"schedule_arn":         "arn:aws:scheduler:us-east-1:123456789012:schedule/etl/nightly",
		"group":                "etl",
		"state":                "ENABLED",
		"target_arn":           smARN("orders"),
		"schedule_expression":  "cron(0 2 * * ? *)",
		"timezone":             "Europe/London",
		"flexible_time_window": "OFF",
	}, nightly.Metadata)

	assert.Subset(t, res.Lineage, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/rule/eventbridge@z/default.hourly", Target: sm, Type: "DEPENDS_ON"},
		{Source: "mrn://asset/rule/eventbridge@z/orders.on-order", Target: sm, Type: "DEPENDS_ON"},
		{Source: "mrn://asset/schedule/eventbridge@z/etl.nightly", Target: sm, Type: "DEPENDS_ON"},
	})
	assert.NotContains(t, res.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/rule/eventbridge@z/default.hourly", Target: "mrn://asset/function/lambda@z/audit", Type: "DEPENDS_ON"})

	// With Lambda targets, the Lambda-only rule and schedule come in, linked to the function.
	res = discover(t, f, map[string]any{"zone": "z", "include_lambda_targets": true})
	assets = byMRN(res)
	assert.Contains(t, assets, "mrn://asset/rule/eventbridge@z/default.lambda-only")
	assert.Contains(t, assets, "mrn://asset/schedule/eventbridge@z/default.ping")
	assert.NotContains(t, assets, "mrn://asset/rule/eventbridge@z/default.to-queue")
	assert.Contains(t, res.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/rule/eventbridge@z/default.hourly", Target: "mrn://asset/function/lambda@z/audit", Type: "DEPENDS_ON"})
	assert.Contains(t, res.Lineage, pluginsdk.LineageEdge{Source: "mrn://asset/schedule/eventbridge@z/default.ping", Target: "mrn://asset/function/lambda@z/audit", Type: "DEPENDS_ON"})

	// Event buses narrow the rules read.
	res = discover(t, f, map[string]any{"zone": "z", "event_buses": []any{"orders"}})
	assets = byMRN(res)
	assert.Contains(t, assets, "mrn://asset/rule/eventbridge@z/orders.on-order")
	assert.NotContains(t, assets, "mrn://asset/rule/eventbridge@z/default.hourly")
}

func TestDiscoverActivitiesAndSwitches(t *testing.T) {
	f := newFake()
	f.activities = []sfntypes.ActivityListItem{{ActivityArn: aws.String("arn:aws:states:us-east-1:123456789012:activity:approve"), Name: aws.String("approve")}}
	res := discover(t, f, nil)
	a := byMRN(res)["mrn://asset/activity/stepfunctions/approve"]
	require.NotNil(t, a.MRN)
	assert.Equal(t, map[string]any{"activity_arn": "arn:aws:states:us-east-1:123456789012:activity:approve"}, a.Metadata)

	f.calls = nil
	res = discover(t, f, map[string]any{"include_activities": false, "include_rules": false, "include_schedules": false})
	assert.Empty(t, res.Assets)
	assert.False(t, called(f, "ListActivities"))
	assert.False(t, called(f, "ListEventBuses"))
	assert.False(t, called(f, "ListSchedules"))
}

// A read that fails for one object fails the run rather than sending the object without those fields (R-PLUGIN-8).
func TestDiscoverFailsOnPartialReads(t *testing.T) {
	for _, call := range []string{"DescribeStateMachine", "sfn.ListTagsForResource", "ListTargetsByRule", "events.ListTagsForResource", "GetSchedule", "ListActivities"} {
		t.Run(call, func(t *testing.T) {
			f := newFake()
			f.addMachine(t, "orders", orderDefinition())
			f.activities = []sfntypes.ActivityListItem{{ActivityArn: aws.String("arn:aws:states:us-east-1:123456789012:activity:a"), Name: aws.String("a")}}
			f.addRule("default", "hourly", evtypes.RuleStateEnabled, smARN("orders"))
			f.addSchedule("etl", "nightly", smARN("orders"), schtypes.ScheduleStateEnabled)
			f.failOn[call] = errors.New("AccessDenied")
			_, err := f.source().Discover(context.Background(), baseConfig(map[string]any{"tags_to_metadata": true}))
			assert.Error(t, err)
		})
	}
}

func TestValidateDefaults(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeActivities)
	assert.True(t, cfg.IncludeRules)
	assert.True(t, cfg.IncludeSchedules)
	assert.False(t, cfg.IncludeLambdaTargets)

	cfg, err = loadConfig(pluginsdk.RawConfig{"include_rules": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeRules)
	assert.True(t, cfg.IncludeSchedules)

	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"credentials": map[string]any{"region": region}})
	assert.NoError(t, err)
}

func TestMetaSchemas(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.Len(t, m.AssetSchemas, 4)
}
