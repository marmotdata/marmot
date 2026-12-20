package stepfunctions

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestWatchReportsEachBadExecutionOnce(t *testing.T) {
	f := newFake()
	f.addMachine(t, "orders", orderDefinition())
	f.addMachine(t, "other", orderDefinition())
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	addStopped(f, "old", "orders", sfntypes.ExecutionStatusFailed, since.Add(-time.Minute))
	addStopped(f, "new", "orders", sfntypes.ExecutionStatusFailed, since.Add(time.Minute))
	addStopped(f, "timed", "orders", sfntypes.ExecutionStatusTimedOut, since.Add(time.Minute))
	addStopped(f, "ok", "orders", sfntypes.ExecutionStatusSucceeded, since.Add(time.Minute))
	addStopped(f, "unwatched", "other", sfntypes.ExecutionStatusFailed, since.Add(time.Minute))
	f.executions[executionARN(smARN("orders"), "new")].Error = aws.String("States.TaskFailed")
	f.executions[executionARN(smARN("orders"), "new")].Cause = aws.String("the order was bad")

	c := &clients{sfn: f}
	w := newWatch(c, map[string]any{"state_machines": []string{"orders"}, "conditions": []string{conditionFailed, conditionTimedOut}}, since)
	var got []pluginsdk.TriggerEvent
	emit := func(e pluginsdk.TriggerEvent) error { got = append(got, e); return nil }

	now := since.Add(2 * time.Minute)
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, got, 2)
	names := map[string]pluginsdk.TriggerEvent{}
	for _, e := range got {
		names[e.Facts["execution_name"].(string)] = e
	}
	ev := names["new"]
	assert.Equal(t, conditionFailed, ev.Facts["condition"])
	assert.Equal(t, "States.TaskFailed", ev.Facts["error"])
	assert.Equal(t, "States.TaskFailed: the order was bad", ev.Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindStateMachine, Name: "orders"}, ev.Target)
	assert.Equal(t, conditionTimedOut, names["timed"].Facts["condition"])

	// The next poll reports nothing new.
	got = nil
	require.NoError(t, w.poll(context.Background(), now.Add(time.Minute), emit))
	assert.Empty(t, got)

	// A redriven execution that fails again is reported again.
	f.executions[executionARN(smARN("orders"), "new")].RedriveCount = aws.Int32(1)
	require.NoError(t, w.poll(context.Background(), now.Add(2*time.Minute), emit))
	require.Len(t, got, 1)
	assert.EqualValues(t, 1, got[0].Facts["redrive_count"])
}

func addStopped(f *fake, name, machine string, st sfntypes.ExecutionStatus, stoppedAt time.Time) {
	exARN := executionARN(smARN(machine), name)
	start := stoppedAt.Add(-time.Minute)
	f.executions[exARN] = &sfn.DescribeExecutionOutput{ExecutionArn: aws.String(exARN), StateMachineArn: aws.String(smARN(machine)), Name: aws.String(name), Status: st, StartDate: &start, StopDate: &stoppedAt}
}
