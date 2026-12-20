package stepfunctions

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	evtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	schtypes "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	account = "123456789012"
	region  = "us-east-1"
)

func smARN(name string) string {
	return "arn:aws:states:" + region + ":" + account + ":stateMachine:" + name
}

// fake is an in-memory AWS holding state machines, executions, rules and schedules. failOn makes the named call fail.
type fake struct {
	machines   []*sfn.DescribeStateMachineOutput
	sfnTags    map[string][]sfntypes.Tag
	activities []sfntypes.ActivityListItem
	executions map[string]*sfn.DescribeExecutionOutput
	history    map[string][]sfntypes.HistoryEvent
	buses      []string
	rules      map[string][]evtypes.Rule
	targets    map[string][]evtypes.Target
	ruleTags   map[string][]evtypes.Tag
	schedules  map[string]*scheduler.GetScheduleOutput
	failOn     map[string]error
	calls      []string
	started    []*sfn.StartExecutionInput
	stopped    []*sfn.StopExecutionInput
	redriven   []*sfn.RedriveExecutionInput
	updated    []*scheduler.UpdateScheduleInput
}

func newFake() *fake {
	return &fake{
		sfnTags:    map[string][]sfntypes.Tag{},
		executions: map[string]*sfn.DescribeExecutionOutput{},
		history:    map[string][]sfntypes.HistoryEvent{},
		buses:      []string{"default"},
		rules:      map[string][]evtypes.Rule{},
		targets:    map[string][]evtypes.Target{},
		ruleTags:   map[string][]evtypes.Tag{},
		schedules:  map[string]*scheduler.GetScheduleOutput{},
		failOn:     map[string]error{},
	}
}

func (f *fake) source() *Source {
	return &Source{newClients: func(context.Context, *Config) (*clients, error) {
		return &clients{sfn: f, events: (*fakeEvents)(f), scheduler: (*fakeScheduler)(f)}, nil
	}}
}

func apiErr(code string) error { return &smithy.GenericAPIError{Code: code, Message: code} }

func (f *fake) call(name string) error {
	f.calls = append(f.calls, name)
	return f.failOn[name]
}

func (f *fake) addMachine(t *testing.T, name string, def any, opts ...func(*sfn.DescribeStateMachineOutput)) {
	t.Helper()
	data, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m := &sfn.DescribeStateMachineOutput{
		StateMachineArn: aws.String(smARN(name)), Name: aws.String(name), Definition: aws.String(string(data)),
		RoleArn: aws.String("arn:aws:iam::" + account + ":role/sfn"), Type: sfntypes.StateMachineTypeStandard,
		Status: sfntypes.StateMachineStatusActive, CreationDate: &created,
	}
	for _, o := range opts {
		o(m)
	}
	f.machines = append(f.machines, m)
}

func (f *fake) ListStateMachines(_ context.Context, _ *sfn.ListStateMachinesInput, _ ...func(*sfn.Options)) (*sfn.ListStateMachinesOutput, error) {
	if err := f.call("ListStateMachines"); err != nil {
		return nil, err
	}
	out := &sfn.ListStateMachinesOutput{}
	for _, m := range f.machines {
		out.StateMachines = append(out.StateMachines, sfntypes.StateMachineListItem{StateMachineArn: m.StateMachineArn, Name: m.Name, Type: m.Type, CreationDate: m.CreationDate})
	}
	return out, nil
}

func (f *fake) DescribeStateMachine(_ context.Context, in *sfn.DescribeStateMachineInput, _ ...func(*sfn.Options)) (*sfn.DescribeStateMachineOutput, error) {
	if err := f.call("DescribeStateMachine"); err != nil {
		return nil, err
	}
	for _, m := range f.machines {
		if aws.ToString(m.StateMachineArn) == aws.ToString(in.StateMachineArn) {
			return m, nil
		}
	}
	return nil, apiErr("StateMachineDoesNotExist")
}

func (f *fake) ListActivities(_ context.Context, _ *sfn.ListActivitiesInput, _ ...func(*sfn.Options)) (*sfn.ListActivitiesOutput, error) {
	if err := f.call("ListActivities"); err != nil {
		return nil, err
	}
	return &sfn.ListActivitiesOutput{Activities: f.activities}, nil
}

func (f *fake) ListTagsForResource(_ context.Context, in *sfn.ListTagsForResourceInput, _ ...func(*sfn.Options)) (*sfn.ListTagsForResourceOutput, error) {
	if err := f.call("sfn.ListTagsForResource"); err != nil {
		return nil, err
	}
	return &sfn.ListTagsForResourceOutput{Tags: f.sfnTags[aws.ToString(in.ResourceArn)]}, nil
}

func (f *fake) DescribeExecution(_ context.Context, in *sfn.DescribeExecutionInput, _ ...func(*sfn.Options)) (*sfn.DescribeExecutionOutput, error) {
	if err := f.call("DescribeExecution"); err != nil {
		return nil, err
	}
	if ex, ok := f.executions[aws.ToString(in.ExecutionArn)]; ok {
		return ex, nil
	}
	return nil, apiErr("ExecutionDoesNotExist")
}

func (f *fake) ListExecutions(_ context.Context, in *sfn.ListExecutionsInput, _ ...func(*sfn.Options)) (*sfn.ListExecutionsOutput, error) {
	if err := f.call("ListExecutions"); err != nil {
		return nil, err
	}
	out := &sfn.ListExecutionsOutput{}
	for _, ex := range f.executions {
		if aws.ToString(ex.StateMachineArn) != aws.ToString(in.StateMachineArn) || (in.StatusFilter != "" && ex.Status != in.StatusFilter) {
			continue
		}
		out.Executions = append(out.Executions, sfntypes.ExecutionListItem{
			ExecutionArn: ex.ExecutionArn, StateMachineArn: ex.StateMachineArn, Name: ex.Name, Status: ex.Status,
			StartDate: ex.StartDate, StopDate: ex.StopDate, RedriveCount: ex.RedriveCount,
		})
	}
	return out, nil
}

func (f *fake) GetExecutionHistory(_ context.Context, in *sfn.GetExecutionHistoryInput, _ ...func(*sfn.Options)) (*sfn.GetExecutionHistoryOutput, error) {
	if err := f.call("GetExecutionHistory"); err != nil {
		return nil, err
	}
	events := f.history[aws.ToString(in.ExecutionArn)]
	out := &sfn.GetExecutionHistoryOutput{Events: events}
	if int(in.MaxResults) < len(events) {
		out.Events, out.NextToken = events[:in.MaxResults], aws.String("more")
	}
	return out, nil
}

func (f *fake) StartExecution(_ context.Context, in *sfn.StartExecutionInput, _ ...func(*sfn.Options)) (*sfn.StartExecutionOutput, error) {
	if err := f.call("StartExecution"); err != nil {
		return nil, err
	}
	f.started = append(f.started, in)
	return &sfn.StartExecutionOutput{ExecutionArn: aws.String(executionARN(aws.ToString(in.StateMachineArn), aws.ToString(in.Name)))}, nil
}

func (f *fake) StopExecution(_ context.Context, in *sfn.StopExecutionInput, _ ...func(*sfn.Options)) (*sfn.StopExecutionOutput, error) {
	if err := f.call("StopExecution"); err != nil {
		return nil, err
	}
	f.stopped = append(f.stopped, in)
	return &sfn.StopExecutionOutput{}, nil
}

func (f *fake) RedriveExecution(_ context.Context, in *sfn.RedriveExecutionInput, _ ...func(*sfn.Options)) (*sfn.RedriveExecutionOutput, error) {
	if err := f.call("RedriveExecution"); err != nil {
		return nil, err
	}
	f.redriven = append(f.redriven, in)
	return &sfn.RedriveExecutionOutput{}, nil
}

type fakeEvents fake

func (e *fakeEvents) f() *fake { return (*fake)(e) }

func (e *fakeEvents) ListEventBuses(_ context.Context, _ *eventbridge.ListEventBusesInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListEventBusesOutput, error) {
	if err := e.f().call("ListEventBuses"); err != nil {
		return nil, err
	}
	out := &eventbridge.ListEventBusesOutput{}
	for _, b := range e.buses {
		out.EventBuses = append(out.EventBuses, evtypes.EventBus{Name: aws.String(b)})
	}
	return out, nil
}

func (e *fakeEvents) ListRules(_ context.Context, in *eventbridge.ListRulesInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListRulesOutput, error) {
	if err := e.f().call("ListRules"); err != nil {
		return nil, err
	}
	return &eventbridge.ListRulesOutput{Rules: e.rules[aws.ToString(in.EventBusName)]}, nil
}

func (e *fakeEvents) ListTargetsByRule(_ context.Context, in *eventbridge.ListTargetsByRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListTargetsByRuleOutput, error) {
	if err := e.f().call("ListTargetsByRule"); err != nil {
		return nil, err
	}
	return &eventbridge.ListTargetsByRuleOutput{Targets: e.targets[aws.ToString(in.EventBusName)+"/"+aws.ToString(in.Rule)]}, nil
}

func (e *fakeEvents) ListTagsForResource(_ context.Context, in *eventbridge.ListTagsForResourceInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListTagsForResourceOutput, error) {
	if err := e.f().call("events.ListTagsForResource"); err != nil {
		return nil, err
	}
	return &eventbridge.ListTagsForResourceOutput{Tags: e.ruleTags[aws.ToString(in.ResourceARN)]}, nil
}

func (e *fakeEvents) rule(bus, name string) *evtypes.Rule {
	for i, r := range e.rules[bus] {
		if aws.ToString(r.Name) == name {
			return &e.rules[bus][i]
		}
	}
	return nil
}

func (e *fakeEvents) DescribeRule(_ context.Context, in *eventbridge.DescribeRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.DescribeRuleOutput, error) {
	if err := e.f().call("DescribeRule"); err != nil {
		return nil, err
	}
	r := e.rule(aws.ToString(in.EventBusName), aws.ToString(in.Name))
	if r == nil {
		return nil, apiErr("ResourceNotFoundException")
	}
	return &eventbridge.DescribeRuleOutput{Name: r.Name, Arn: r.Arn, State: r.State, ScheduleExpression: r.ScheduleExpression, EventPattern: r.EventPattern, ManagedBy: r.ManagedBy, EventBusName: in.EventBusName}, nil
}

func (e *fakeEvents) EnableRule(_ context.Context, in *eventbridge.EnableRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.EnableRuleOutput, error) {
	if err := e.f().call("EnableRule"); err != nil {
		return nil, err
	}
	e.rule(aws.ToString(in.EventBusName), aws.ToString(in.Name)).State = evtypes.RuleStateEnabled
	return &eventbridge.EnableRuleOutput{}, nil
}

func (e *fakeEvents) DisableRule(_ context.Context, in *eventbridge.DisableRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.DisableRuleOutput, error) {
	if err := e.f().call("DisableRule"); err != nil {
		return nil, err
	}
	e.rule(aws.ToString(in.EventBusName), aws.ToString(in.Name)).State = evtypes.RuleStateDisabled
	return &eventbridge.DisableRuleOutput{}, nil
}

type fakeScheduler fake

func (s *fakeScheduler) f() *fake { return (*fake)(s) }

func (s *fakeScheduler) ListSchedules(_ context.Context, _ *scheduler.ListSchedulesInput, _ ...func(*scheduler.Options)) (*scheduler.ListSchedulesOutput, error) {
	if err := s.f().call("ListSchedules"); err != nil {
		return nil, err
	}
	out := &scheduler.ListSchedulesOutput{}
	for _, sc := range s.schedules {
		out.Schedules = append(out.Schedules, schtypes.ScheduleSummary{Name: sc.Name, GroupName: sc.GroupName, Arn: sc.Arn, State: sc.State, Target: &schtypes.TargetSummary{Arn: sc.Target.Arn}})
	}
	return out, nil
}

func (s *fakeScheduler) GetSchedule(_ context.Context, in *scheduler.GetScheduleInput, _ ...func(*scheduler.Options)) (*scheduler.GetScheduleOutput, error) {
	if err := s.f().call("GetSchedule"); err != nil {
		return nil, err
	}
	if sc, ok := s.schedules[aws.ToString(in.GroupName)+"/"+aws.ToString(in.Name)]; ok {
		return sc, nil
	}
	return nil, apiErr("ResourceNotFoundException")
}

func (s *fakeScheduler) UpdateSchedule(_ context.Context, in *scheduler.UpdateScheduleInput, _ ...func(*scheduler.Options)) (*scheduler.UpdateScheduleOutput, error) {
	if err := s.f().call("UpdateSchedule"); err != nil {
		return nil, err
	}
	s.updated = append(s.updated, in)
	sc := s.schedules[aws.ToString(in.GroupName)+"/"+aws.ToString(in.Name)]
	sc.State = in.State
	now := time.Now()
	sc.LastModificationDate = &now
	return &scheduler.UpdateScheduleOutput{}, nil
}

func (f *fake) addSchedule(group, name, target string, state schtypes.ScheduleState) {
	key := group + "/" + name
	f.schedules[key] = &scheduler.GetScheduleOutput{
		Arn: aws.String(fmt.Sprintf("arn:aws:scheduler:%s:%s:schedule/%s/%s", region, account, group, name)), Name: aws.String(name), GroupName: aws.String(group),
		ScheduleExpression: aws.String("cron(0 2 * * ? *)"), ScheduleExpressionTimezone: aws.String("Europe/London"), Description: aws.String("Nightly run"),
		State: state, FlexibleTimeWindow: &schtypes.FlexibleTimeWindow{Mode: schtypes.FlexibleTimeWindowModeOff},
		Target: &schtypes.Target{Arn: aws.String(target), RoleArn: aws.String("arn:aws:iam::" + account + ":role/sched"), Input: aws.String("{}")},
	}
}

func (f *fake) addRule(bus, name string, state evtypes.RuleState, targets ...string) {
	ruleARN := "arn:aws:events:" + region + ":" + account + ":rule/" + name
	if bus != "default" {
		ruleARN = "arn:aws:events:" + region + ":" + account + ":rule/" + bus + "/" + name
	}
	f.rules[bus] = append(f.rules[bus], evtypes.Rule{Name: aws.String(name), Arn: aws.String(ruleARN), State: state, EventBusName: aws.String(bus), ScheduleExpression: aws.String("rate(1 hour)")})
	for i, t := range targets {
		f.targets[bus+"/"+name] = append(f.targets[bus+"/"+name], evtypes.Target{Id: aws.String(fmt.Sprint(i)), Arn: aws.String(t)})
	}
}

const origin = "task_run:5e1f0000-0000-4000-8000-000000000001"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func baseConfig(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"credentials": map[string]any{"region": region, "id": "x", "secret": "y"}}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func called(f *fake, name string) bool {
	for _, c := range f.calls {
		if c == name {
			return true
		}
	}
	return false
}
