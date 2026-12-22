// Package stepfunctions catalogues AWS Step Functions: state machines with a summary of their definitions, activities, and the EventBridge rules and EventBridge Scheduler schedules that start state machines. Lineage runs from each state machine to the functions, jobs, queues, topics, tables, buckets and streams its Task states use, and from each rule or schedule to the state machines it starts. It also offers tools to read executions and to start, stop and redrive them and enable or disable rules and schedules, and a trigger that reports failed executions.
package stepfunctions

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	evtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	"github.com/aws/aws-sdk-go-v2/service/sfn"
	sfntypes "github.com/aws/aws-sdk-go-v2/service/sfn/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "stepfunctions",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "AWS Step Functions",
		Description:   "Discover state machines, activities and the EventBridge rules and schedules that start them, with lineage to the AWS resources each workflow uses",
		Icon:          "stepfunctions",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(StateMachineFields{}, typeStateMachine, "The metadata a Step Functions state machine carries."),
			pluginsdk.AssetSchemaOf(ActivityFields{}, typeActivity, "The metadata a Step Functions activity carries."),
			pluginsdk.AssetSchemaOf(RuleFields{}, typeRule, "The metadata an EventBridge rule carries."),
			pluginsdk.AssetSchemaOf(ScheduleFields{}, typeSchedule, "The metadata an EventBridge Scheduler schedule carries."),
		},
	}
}

// Config for the Step Functions plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	*pluginsdk.AWSConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	IncludeActivities    bool     `json:"include_activities" group:"Discovery" label:"Activities" description:"Catalog activities, the tasks that workers outside AWS poll for." default:"true"`
	IncludeRules         bool     `json:"include_rules" group:"Discovery" label:"EventBridge rules" description:"Catalog the EventBridge rules that start a state machine." default:"true"`
	IncludeSchedules     bool     `json:"include_schedules" group:"Discovery" label:"EventBridge schedules" description:"Catalog the EventBridge Scheduler schedules that start a state machine. Scheduler tags groups rather than schedules, so schedules carry no tags, and one using the universal target is not recognised." default:"true"`
	IncludeLambdaTargets bool     `json:"include_lambda_targets,omitempty" group:"Discovery" label:"Lambda targets" description:"Also catalog rules and schedules that invoke a Lambda function, linked to the function." default:"false"`
	EventBuses           []string `json:"event_buses,omitempty" group:"Discovery" label:"Event buses" description:"Only read rules on these event buses. Leave empty for every bus in the region."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which state machines, rules and schedules tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
credentials:
  region: "us-east-1"
  role_arn: "arn:aws:iam::123456789012:role/marmot"
include_lambda_targets: true
tools:
  state_machines: ["order-pipeline"]
  rules: ["default/hourly-orders"]
tags:
  - "aws"
`

// Source implements the Step Functions plugin.
type Source struct {
	// newClients builds the AWS clients; tests replace it with fakes.
	newClients func(ctx context.Context, config *Config) (*clients, error)
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// loadConfig decodes a config and sets every default, checking the raw config for the bools that default to true.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.AWSConfig == nil {
		config.AWSConfig = &pluginsdk.AWSConfig{}
	}
	for key, field := range map[string]*bool{
		"include_activities": &config.IncludeActivities,
		"include_rules":      &config.IncludeRules,
		"include_schedules":  &config.IncludeSchedules,
	} {
		if _, set := rawConfig[key]; !set {
			*field = true
		}
	}
	return config, nil
}

// Validate checks the configuration without calling AWS.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Federate(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

func (s *Source) clients(ctx context.Context, config *Config) (*clients, error) {
	if s.newClients != nil {
		return s.newClients(ctx, config)
	}
	awsCfg, err := config.NewAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating AWS config: %w", err)
	}
	return &clients{
		sfn:       sfn.NewFromConfig(awsCfg),
		events:    eventbridge.NewFromConfig(awsCfg),
		scheduler: scheduler.NewFromConfig(awsCfg),
	}, nil
}

// clientsFor loads a raw config and builds its clients, for tools and triggers.
func (s *Source) clientsFor(ctx context.Context, rawConfig pluginsdk.RawConfig) (*Config, *clients, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.clients(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	return config, c, nil
}

type discovery struct {
	config *Config
	c      *clients
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
}

// Discover catalogues the region's state machines, activities, and the rules and schedules that start state machines. Any read that fails fails the run, so an asset is never sent with fields missing.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, c, err := s.clientsFor(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, c: c, result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}, edges: map[string]bool{}}
	if err := d.stateMachines(ctx); err != nil {
		return nil, err
	}
	if config.IncludeActivities {
		if err := d.activities(ctx); err != nil {
			return nil, err
		}
	}
	if config.IncludeRules {
		if err := d.rules(ctx); err != nil {
			return nil, err
		}
	}
	if config.IncludeSchedules {
		if err := d.schedules(ctx); err != nil {
			return nil, err
		}
	}
	return d.result, nil
}

func (d *discovery) mrn(r ref) string {
	return d.config.AssetMRN(r.Type, r.Provider, r.Name)
}

func (d *discovery) addEdge(source, target, edgeType string) {
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// link adds the edge from the asset at owner to a resource it uses. A resource in another account or region is left out: MRNs name resources by name within a zone, and a zone is one account's region.
func (d *discovery) link(owner string, ownerARN arn.ARN, r ref) {
	if (r.Account != "" && r.Account != ownerARN.AccountID) || (r.Region != "" && r.Region != ownerARN.Region) {
		return
	}
	target := d.mrn(r)
	switch r.Access {
	case accessRead:
		d.addEdge(target, owner, "FEEDS")
	case accessWrite:
		d.addEdge(owner, target, "PRODUCES")
	default:
		d.addEdge(owner, target, "DEPENDS_ON")
	}
}

func (d *discovery) asset(name, assetType, provider, description string, path []string, metadata map[string]any) {
	m := d.config.AssetMRN(assetType, provider, path...)
	a := pluginsdk.Asset{
		Name:      aws.String(name),
		MRN:       &m,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		a.Description = aws.String(description)
	}
	d.result.Assets = append(d.result.Assets, a)
}

// tagMetadata starts an asset's metadata with its tags when tags go to metadata.
func (d *discovery) tagMetadata(tags map[string]string) map[string]any {
	if !d.config.TagsToMetadata {
		return map[string]any{}
	}
	return pluginsdk.ProcessAWSTags(true, d.config.IncludeTags, tags)
}

func (d *discovery) sfnTags(ctx context.Context, resourceARN string) (map[string]any, error) {
	if !d.config.TagsToMetadata {
		return map[string]any{}, nil
	}
	out, err := d.c.sfn.ListTagsForResource(ctx, &sfn.ListTagsForResourceInput{ResourceArn: aws.String(resourceARN)})
	if err != nil {
		return nil, fmt.Errorf("reading the tags of %s: %w", resourceARN, err)
	}
	tags := map[string]string{}
	for _, t := range out.Tags {
		tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return d.tagMetadata(tags), nil
}

func formatTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (d *discovery) stateMachines(ctx context.Context) error {
	var items []sfntypes.StateMachineListItem
	var token *string
	for {
		out, err := d.c.sfn.ListStateMachines(ctx, &sfn.ListStateMachinesInput{NextToken: token})
		if err != nil {
			return fmt.Errorf("listing state machines: %w", err)
		}
		items = append(items, out.StateMachines...)
		if token = out.NextToken; token == nil {
			break
		}
	}
	for _, item := range items {
		if err := d.stateMachine(ctx, aws.ToString(item.StateMachineArn)); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) stateMachine(ctx context.Context, smARN string) error {
	sm, err := d.c.sfn.DescribeStateMachine(ctx, &sfn.DescribeStateMachineInput{StateMachineArn: aws.String(smARN)})
	if err != nil {
		return fmt.Errorf("describing state machine %s: %w", smARN, err)
	}
	def, err := parseDefinition(aws.ToString(sm.Definition))
	if err != nil {
		return fmt.Errorf("state machine %s: %w", smARN, err)
	}
	owner, err := arn.Parse(smARN)
	if err != nil {
		return fmt.Errorf("state machine ARN %q: %w", smARN, err)
	}
	md, err := d.sfnTags(ctx, smARN)
	if err != nil {
		return err
	}
	name := aws.ToString(sm.Name)
	md["state_machine_arn"] = smARN
	md["type"] = string(sm.Type)
	md["status"] = string(sm.Status)
	md["role_arn"] = aws.ToString(sm.RoleArn)
	setIf(md, "creation_date", formatTime(sm.CreationDate))
	if lc := sm.LoggingConfiguration; lc != nil {
		md["logging_level"] = string(lc.Level)
		md["include_execution_data"] = lc.IncludeExecutionData
	}
	if tc := sm.TracingConfiguration; tc != nil {
		md["tracing_enabled"] = tc.Enabled
	}
	if ec := sm.EncryptionConfiguration; ec != nil {
		md["encryption_type"] = string(ec.Type)
	}
	if def.Comment != "" {
		md["comment"] = def.Comment
	}
	md["query_language"] = def.QueryLanguage
	md["start_at"] = def.StartAt
	md["state_count"] = def.StateCount
	md["task_count"] = def.TaskCount
	md["state_types"] = countList(def.StateTypes)
	if len(def.Resources) > 0 {
		md["task_resources"] = strings.Join(def.Resources, ", ")
	}

	description := aws.ToString(sm.Description)
	if description == "" {
		description = def.Comment
	}
	d.asset(name, typeStateMachine, providerStepFunctions, description, []string{name}, md)
	self := d.config.AssetMRN(typeStateMachine, providerStepFunctions, name)
	for _, r := range def.Refs {
		d.link(self, owner, r)
	}
	return nil
}

// countList renders counts by name as "Choice: 1, Task: 3", sorted by name.
func countList(counts map[string]int) string {
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, fmt.Sprintf("%s: %d", n, counts[n]))
	}
	return strings.Join(parts, ", ")
}

func (d *discovery) activities(ctx context.Context) error {
	var token *string
	for {
		out, err := d.c.sfn.ListActivities(ctx, &sfn.ListActivitiesInput{NextToken: token})
		if err != nil {
			return fmt.Errorf("listing activities: %w", err)
		}
		for _, a := range out.Activities {
			activityARN := aws.ToString(a.ActivityArn)
			md, err := d.sfnTags(ctx, activityARN)
			if err != nil {
				return err
			}
			md["activity_arn"] = activityARN
			setIf(md, "creation_date", formatTime(a.CreationDate))
			name := aws.ToString(a.Name)
			d.asset(name, typeActivity, providerStepFunctions, "", []string{name}, md)
		}
		if token = out.NextToken; token == nil {
			return nil
		}
	}
}

// targetRef reads a rule or schedule target ARN as a state machine, or as a Lambda function when those are wanted.
func (d *discovery) targetRef(targetARN string) (ref, bool) {
	a, err := arn.Parse(targetARN)
	if err != nil {
		return ref{}, false
	}
	switch {
	case a.Service == "states" && strings.HasPrefix(a.Resource, "stateMachine:"):
		r := stateMachineRef(targetARN)
		if len(r) == 1 {
			return r[0], true
		}
	case a.Service == "lambda" && strings.HasPrefix(a.Resource, "function:") && d.config.IncludeLambdaTargets:
		return ref{Type: "Function", Provider: "Lambda", Name: lambdaName(strings.TrimPrefix(a.Resource, "function:")), Access: accessInvoke, Account: a.AccountID, Region: a.Region}, true
	}
	return ref{}, false
}

func (d *discovery) rules(ctx context.Context) error {
	var buses []string
	var token *string
	for {
		out, err := d.c.events.ListEventBuses(ctx, &eventbridge.ListEventBusesInput{NextToken: token})
		if err != nil {
			return fmt.Errorf("listing event buses: %w", err)
		}
		for _, b := range out.EventBuses {
			name := aws.ToString(b.Name)
			if len(d.config.EventBuses) == 0 || slices.Contains(d.config.EventBuses, name) {
				buses = append(buses, name)
			}
		}
		if token = out.NextToken; token == nil {
			break
		}
	}
	for _, bus := range buses {
		var token *string
		for {
			out, err := d.c.events.ListRules(ctx, &eventbridge.ListRulesInput{EventBusName: aws.String(bus), NextToken: token})
			if err != nil {
				return fmt.Errorf("listing the rules of event bus %s: %w", bus, err)
			}
			for _, rule := range out.Rules {
				if err := d.rule(ctx, bus, rule); err != nil {
					return err
				}
			}
			if token = out.NextToken; token == nil {
				break
			}
		}
	}
	return nil
}

func (d *discovery) rule(ctx context.Context, bus string, rule evtypes.Rule) error {
	name, ruleARN := aws.ToString(rule.Name), aws.ToString(rule.Arn)
	var targets []evtypes.Target
	var token *string
	for {
		out, err := d.c.events.ListTargetsByRule(ctx, &eventbridge.ListTargetsByRuleInput{Rule: rule.Name, EventBusName: aws.String(bus), NextToken: token})
		if err != nil {
			return fmt.Errorf("listing the targets of rule %s on event bus %s: %w", name, bus, err)
		}
		targets = append(targets, out.Targets...)
		if token = out.NextToken; token == nil {
			break
		}
	}
	var refs []ref
	var targetARNs []string
	for _, t := range targets {
		targetARNs = append(targetARNs, aws.ToString(t.Arn))
		if r, ok := d.targetRef(aws.ToString(t.Arn)); ok {
			refs = append(refs, r)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	owner, err := arn.Parse(ruleARN)
	if err != nil {
		return fmt.Errorf("rule ARN %q: %w", ruleARN, err)
	}
	md := map[string]any{}
	if d.config.TagsToMetadata {
		out, err := d.c.events.ListTagsForResource(ctx, &eventbridge.ListTagsForResourceInput{ResourceARN: aws.String(ruleARN)})
		if err != nil {
			return fmt.Errorf("reading the tags of rule %s: %w", ruleARN, err)
		}
		tags := map[string]string{}
		for _, t := range out.Tags {
			tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
		}
		md = d.tagMetadata(tags)
	}
	sort.Strings(targetARNs)
	md["rule_arn"] = ruleARN
	md["event_bus"] = bus
	md["state"] = string(rule.State)
	setIf(md, "schedule_expression", aws.ToString(rule.ScheduleExpression))
	setIf(md, "event_pattern", aws.ToString(rule.EventPattern))
	setIf(md, "role_arn", aws.ToString(rule.RoleArn))
	setIf(md, "managed_by", aws.ToString(rule.ManagedBy))
	md["target_arns"] = strings.Join(targetARNs, ", ")
	md["target_count"] = len(targets)
	d.asset(name, typeRule, providerEventBridge, aws.ToString(rule.Description), []string{bus, name}, md)
	self := d.config.AssetMRN(typeRule, providerEventBridge, bus, name)
	for _, r := range refs {
		d.link(self, owner, r)
	}
	return nil
}

func setIf(md map[string]any, key, value string) {
	if value != "" {
		md[key] = value
	}
}

func (d *discovery) schedules(ctx context.Context) error {
	var token *string
	for {
		out, err := d.c.scheduler.ListSchedules(ctx, &scheduler.ListSchedulesInput{NextToken: token})
		if err != nil {
			return fmt.Errorf("listing schedules: %w", err)
		}
		for _, sum := range out.Schedules {
			if sum.Target == nil {
				continue
			}
			if _, ok := d.targetRef(aws.ToString(sum.Target.Arn)); !ok {
				continue
			}
			if err := d.schedule(ctx, aws.ToString(sum.GroupName), aws.ToString(sum.Name)); err != nil {
				return err
			}
		}
		if token = out.NextToken; token == nil {
			return nil
		}
	}
}

func (d *discovery) schedule(ctx context.Context, group, name string) error {
	sc, err := d.c.scheduler.GetSchedule(ctx, &scheduler.GetScheduleInput{Name: aws.String(name), GroupName: aws.String(group)})
	if err != nil {
		return fmt.Errorf("reading schedule %s in group %s: %w", name, group, err)
	}
	if sc.Target == nil {
		return fmt.Errorf("schedule %s in group %s has no target", name, group)
	}
	targetARN := aws.ToString(sc.Target.Arn)
	r, ok := d.targetRef(targetARN)
	if !ok {
		return nil
	}
	scheduleARN := aws.ToString(sc.Arn)
	owner, err := arn.Parse(scheduleARN)
	if err != nil {
		return fmt.Errorf("schedule ARN %q: %w", scheduleARN, err)
	}
	// EventBridge Scheduler tags schedule groups, not schedules, so a schedule has no tags of its own.
	md := map[string]any{
		"schedule_arn": scheduleARN,
		"group":        group,
		"state":        string(sc.State),
		"target_arn":   targetARN,
	}
	setIf(md, "schedule_expression", aws.ToString(sc.ScheduleExpression))
	setIf(md, "timezone", aws.ToString(sc.ScheduleExpressionTimezone))
	if ftw := sc.FlexibleTimeWindow; ftw != nil {
		window := string(ftw.Mode)
		if ftw.MaximumWindowInMinutes != nil {
			window = fmt.Sprintf("%s (%d minutes)", window, *ftw.MaximumWindowInMinutes)
		}
		md["flexible_time_window"] = window
	}
	setIf(md, "start_date", formatTime(sc.StartDate))
	setIf(md, "end_date", formatTime(sc.EndDate))
	setIf(md, "action_after_completion", string(sc.ActionAfterCompletion))
	setIf(md, "creation_date", formatTime(sc.CreationDate))
	d.asset(name, typeSchedule, providerEventBridge, aws.ToString(sc.Description), []string{group, name}, md)
	d.link(d.config.AssetMRN(typeSchedule, providerEventBridge, group, name), owner, r)
	return nil
}
