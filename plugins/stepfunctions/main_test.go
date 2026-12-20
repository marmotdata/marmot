package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	evtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	schtypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const origin = "task_run:5e1f0000-0000-4000-8000-000000000002"

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, and Validate must accept a config with only a region.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "stepfunctions", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 10)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"credentials": map[string]any{"region": "us-east-1"}})
	assert.NoError(t, err)
}

// TestToolsAgainstMoto seeds a Moto server, set by STEPFUNCTIONS_MOTO_ENDPOINT (for example http://127.0.0.1:5000), with a state machine, a rule and a schedule, and runs read and write tools through the built binary against it. Without the endpoint it skips; test/e2e/plugins/stepfunctions starts a Moto it can point at.
func TestToolsAgainstMoto(t *testing.T) {
	endpoint := os.Getenv("STEPFUNCTIONS_MOTO_ENDPOINT")
	if endpoint == "" {
		t.Skip("STEPFUNCTIONS_MOTO_ENDPOINT is not set")
	}
	bin := plugintest.Build(t, ".")
	ctx := context.Background()
	smARN, ruleName, scheduleName := seedMoto(t, endpoint)
	config := pluginsdk.RawConfig{
		"credentials": map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint},
		"tools":       map[string]any{"state_machines": []any{smARN}, "rules": []any{ruleName}, "schedules": []any{"default/" + scheduleName}},
	}
	req := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
	}

	// Write: plan and start an execution, then a second execute of the same plan is refused, since the execution now exists.
	start := req("start_execution", map[string]any{"state_machine_arn": smARN, "input": `{"order": 7}`})
	plan, err := bin.PlanTool(ctx, config, start)
	require.NoError(t, err)
	start.Precondition = plan.Precondition
	res, err := bin.ExecuteTool(ctx, config, start)
	require.NoError(t, err)
	var after map[string]any
	require.NoError(t, json.Unmarshal(res.After, &after))
	exARN, _ := after["execution_arn"].(string)
	require.NotEmpty(t, exARN)
	_, err = bin.ExecuteTool(ctx, config, start)
	assert.Error(t, err)

	// Read: the execution is there and running.
	res, err = bin.ExecuteTool(ctx, config, req("describe_execution", map[string]any{"execution_arn": exARN}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "RUNNING", out["status"])
	assert.EqualValues(t, len(`{"order": 7}`), out["input_bytes"])

	// Write: stop it; it ends aborted.
	stop := req("stop_execution", map[string]any{"execution_arn": exARN, "reason": "test"})
	plan, err = bin.PlanTool(ctx, config, stop)
	require.NoError(t, err)
	stop.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, config, stop)
	require.NoError(t, err)
	res, err = bin.ExecuteTool(ctx, config, req("describe_execution", map[string]any{"execution_arn": exARN}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "ABORTED", out["status"])

	// Reversible pair: disable the rule, then run the undo the result carries.
	disable := req("disable_rule", map[string]any{"rule_name": ruleName})
	plan, err = bin.PlanTool(ctx, config, disable)
	require.NoError(t, err)
	disable.Precondition = plan.Precondition
	res, err = bin.ExecuteTool(ctx, config, disable)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	undo := req(res.Undo.Tool, res.Undo.Params)
	plan, err = bin.PlanTool(ctx, config, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, config, undo)
	require.NoError(t, err)

	// Disabling the schedule keeps every other field, its time zone included.
	disable = req("disable_schedule", map[string]any{"group": "default", "schedule_name": scheduleName})
	plan, err = bin.PlanTool(ctx, config, disable)
	require.NoError(t, err)
	disable.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, config, disable)
	require.NoError(t, err)
	sc, err := schedulerClient(endpoint).GetSchedule(ctx, &scheduler.GetScheduleInput{Name: aws.String(scheduleName)})
	require.NoError(t, err)
	assert.Equal(t, schtypes.ScheduleStateDisabled, sc.State)
	assert.Equal(t, "Europe/London", aws.ToString(sc.ScheduleExpressionTimezone))
	assert.Equal(t, `{"from":"schedule"}`, aws.ToString(sc.Target.Input))
}

func awsConfig(endpoint string) aws.Config {
	return aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("e2e", "e2e", ""), BaseEndpoint: aws.String(endpoint)}
}

func schedulerClient(endpoint string) *scheduler.Client {
	return scheduler.NewFromConfig(awsConfig(endpoint))
}

// seedMoto creates a state machine with a rule and a schedule that start it, under names unique to this run.
func seedMoto(t *testing.T, endpoint string) (smARN, ruleName, scheduleName string) {
	t.Helper()
	ctx := context.Background()
	cfg := awsConfig(endpoint)
	suffix := fmt.Sprint(time.Now().UnixNano())
	role := "arn:aws:iam::123456789012:role/sfn"
	sm, err := sfn.NewFromConfig(cfg).CreateStateMachine(ctx, &sfn.CreateStateMachineInput{
		Name: aws.String("tools-" + suffix), RoleArn: aws.String(role),
		Definition: aws.String(`{"StartAt":"A","States":{"A":{"Type":"Pass","End":true}}}`),
	})
	require.NoError(t, err)
	ruleName, scheduleName = "tools-rule-"+suffix, "tools-schedule-"+suffix
	events := eventbridge.NewFromConfig(cfg)
	_, err = events.PutRule(ctx, &eventbridge.PutRuleInput{Name: aws.String(ruleName), ScheduleExpression: aws.String("rate(1 hour)"), State: evtypes.RuleStateEnabled})
	require.NoError(t, err)
	_, err = events.PutTargets(ctx, &eventbridge.PutTargetsInput{Rule: aws.String(ruleName), Targets: []evtypes.Target{{Id: aws.String("sm"), Arn: sm.StateMachineArn, RoleArn: aws.String(role)}}})
	require.NoError(t, err)
	_, err = schedulerClient(endpoint).CreateSchedule(ctx, &scheduler.CreateScheduleInput{
		Name: aws.String(scheduleName), ScheduleExpression: aws.String("cron(0 2 * * ? *)"), ScheduleExpressionTimezone: aws.String("Europe/London"),
		FlexibleTimeWindow: &schtypes.FlexibleTimeWindow{Mode: schtypes.FlexibleTimeWindowModeOff}, State: schtypes.ScheduleStateEnabled,
		Target: &schtypes.Target{Arn: sm.StateMachineArn, RoleArn: aws.String(role), Input: aws.String(`{"from":"schedule"}`)},
	})
	require.NoError(t, err)
	return aws.ToString(sm.StateMachineArn), ruleName, scheduleName
}
