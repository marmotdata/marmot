package marmot

import (
	"context"
	"strings"

	apiclient "github.com/marmotdata/marmot/sdk/go/internal/gen/client"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/actions"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/pipeline_tools"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// Action is a change asked for through a plugin tool: its plan, approvals and outcome, and what the caller may do about it.
type Action = models.ToolAction

// ActionList is a page of changes.
type ActionList = models.ToolActionList

// ActionEvent is one entry about a change in the action log.
type ActionEvent = models.ActionsEvent

// ActionTool is a tool that can be asked for.
type ActionTool = models.ActionsTool

// ActionSettings says whether every agent and every change is paused.
type ActionSettings = models.ActionsSettings

// ActionLogVerification is what checking the action log found.
type ActionLogVerification = models.ActionsLogVerification

// PipelineTools is what a pipeline's plugin can do and what of it is switched on.
type PipelineTools = models.PipelineTools

// PipelineToolsList is a page of pipelines with their tools.
type PipelineToolsList = models.PipelineToolsList

// TriggerSettings are what a trigger is switched on with.
type TriggerSettings = models.PipelineTriggerSettings

// LocalRunnerState is what the local runner is doing on the server that answered.
type LocalRunnerState = models.LocalRunnerState

// ActionListOptions filters ActionsService.List. Pipeline is a pipeline's ID.
type ActionListOptions struct {
	Statuses []string
	Pipeline string
	Search   string
	Waiting  bool
	Limit    int64
	Offset   int64
}

// ActionsService reads the changes asked for through plugin tools and can pause them all, and every agent with them. People decide changes in Marmot, signed in as themselves, so nothing here approves one.
type ActionsService struct {
	gen *apiclient.Marmot
}

// List returns the changes the caller may see, newest first.
func (s *ActionsService) List(ctx context.Context, opts ActionListOptions) (*ActionList, error) {
	p := actions.NewListToolActionsParams().WithContext(ctx)
	if len(opts.Statuses) > 0 {
		status := strings.Join(opts.Statuses, ",")
		p = p.WithStatus(&status)
	}
	if opts.Pipeline != "" {
		p = p.WithPipeline(&opts.Pipeline)
	}
	if opts.Search != "" {
		p = p.WithSearch(&opts.Search)
	}
	if opts.Waiting {
		p = p.WithWaiting(&opts.Waiting)
	}
	if opts.Limit > 0 {
		p = p.WithLimit(&opts.Limit)
	}
	if opts.Offset > 0 {
		p = p.WithOffset(&opts.Offset)
	}
	resp, err := s.gen.Actions.ListToolActions(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Get returns one change.
func (s *ActionsService) Get(ctx context.Context, id string) (*Action, error) {
	resp, err := s.gen.Actions.GetToolAction(actions.NewGetToolActionParams().WithContext(ctx).WithID(id), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Events returns what happened to a change, oldest first.
func (s *ActionsService) Events(ctx context.Context, id string) ([]*ActionEvent, error) {
	resp, err := s.gen.Actions.ListToolActionEvents(actions.NewListToolActionEventsParams().WithContext(ctx).WithID(id), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload.Events, nil
}

// ForAsset returns the tools that can act on an asset.
func (s *ActionsService) ForAsset(ctx context.Context, assetID string) ([]*ActionTool, error) {
	resp, err := s.gen.Actions.ListAssetTools(actions.NewListAssetToolsParams().WithContext(ctx).WithID(assetID), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload.Tools, nil
}

// Settings returns whether every agent and every change is paused, by whom and why.
func (s *ActionsService) Settings(ctx context.Context) (*ActionSettings, error) {
	resp, err := s.gen.Actions.GetToolActionSettings(actions.NewGetToolActionSettingsParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Pause stops every agent and every change until a person resumes them in Marmot.
func (s *ActionsService) Pause(ctx context.Context, reason string) (*ActionSettings, error) {
	paused := true
	p := actions.NewSetToolActionSettingsParams().WithContext(ctx).WithSettings(&models.ToolActionSettingsRequest{Paused: &paused, Reason: reason})
	resp, err := s.gen.Actions.SetToolActionSettings(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// VerifyLog checks the action log. Give what an earlier check returned, kept outside Marmot's database, to also find a log rebuilt or cut short since, or nil.
func (s *ActionsService) VerifyLog(ctx context.Context, earlier *ActionLogVerification) (*ActionLogVerification, error) {
	p := actions.NewVerifyToolActionLogParams().WithContext(ctx)
	if earlier != nil {
		p = p.WithEntries(&earlier.Entries).WithHead(&earlier.Head)
	}
	resp, err := s.gen.Actions.VerifyToolActionLog(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// PipelineToolsListOptions filters PipelineToolsService.List.
type PipelineToolsListOptions struct {
	Search string
	Limit  int64
	Offset int64
}

// PipelineToolsService reads and switches the tools and triggers of pipelines' plugins.
type PipelineToolsService struct {
	gen *apiclient.Marmot
}

// List returns pipelines by name with their tools.
func (s *PipelineToolsService) List(ctx context.Context, opts PipelineToolsListOptions) (*PipelineToolsList, error) {
	p := pipeline_tools.NewListPipelineToolsParams().WithContext(ctx)
	if opts.Search != "" {
		p = p.WithSearch(&opts.Search)
	}
	if opts.Limit > 0 {
		p = p.WithLimit(&opts.Limit)
	}
	if opts.Offset > 0 {
		p = p.WithOffset(&opts.Offset)
	}
	resp, err := s.gen.PipelineTools.ListPipelineTools(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Get returns one pipeline's tools by the pipeline's ID.
func (s *PipelineToolsService) Get(ctx context.Context, pipelineID string) (*PipelineTools, error) {
	resp, err := s.gen.PipelineTools.GetPipelineTools(pipeline_tools.NewGetPipelineToolsParams().WithContext(ctx).WithPipeline(pipelineID), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Set switches on exactly these tools and triggers for a pipeline and everything else off.
func (s *PipelineToolsService) Set(ctx context.Context, pipelineID string, tools []string, triggers map[string]TriggerSettings) (*PipelineTools, error) {
	// Sent as null they would read as left out, which the server refuses.
	if tools == nil {
		tools = []string{}
	}
	if triggers == nil {
		triggers = map[string]TriggerSettings{}
	}
	p := pipeline_tools.NewSetPipelineToolsParams().WithContext(ctx).WithPipeline(pipelineID).WithTools(&models.SetPipelineToolsRequest{Tools: tools, Triggers: triggers})
	resp, err := s.gen.PipelineTools.SetPipelineTools(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// LocalRunner returns what the process that runs tools for Marmot is doing.
func (s *PipelineToolsService) LocalRunner(ctx context.Context) (*LocalRunnerState, error) {
	resp, err := s.gen.PipelineTools.GetLocalRunner(pipeline_tools.NewGetLocalRunnerParams().WithContext(ctx), nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}
