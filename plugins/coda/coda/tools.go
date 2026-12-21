package coda

import (
	"context"
	"errors"
	"net/http"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Docs []string `json:"docs,omitempty" label:"Docs tools may change" description:"IDs of the docs whose table rows tools may add, change and delete. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	return checkIDs("tools.docs", c.Docs)
}

func (c *ToolsConfig) writable(docID string) bool {
	return slices.Contains(c.Docs, docID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindTable pluginsdk.TargetKind = "coda/table"
	kindRow   pluginsdk.TargetKind = "coda/row"
)

// Tool names and bounds.
const (
	toolAddRow    = "add_row"
	toolDeleteRow = "delete_row"
	toolUpdateRow = "update_row"
	idChars       = `[A-Za-z0-9_-]{1,64}`
	receiptHexLen = 32
	maxCells      = 64
	// maxCellsLength bounds the cells parameter: at most maxCells lines of a column and a value.
	maxCellsLength = 16 << 10
)

var (
	docIDParam = pluginsdk.ToolParam{
		Name: "doc_id", Description: "ID of the doc, the part of its URL after _d, as the doc's metadata in Marmot gives it", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars,
	}
	tableIDParam = pluginsdk.ToolParam{
		Name: "table_id", Description: "ID of the table, such as grid-pqRst-U, as the table's metadata in Marmot gives it. Views are refused", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars,
	}
	rowIDParam = pluginsdk.ToolParam{
		Name: "row_id", Description: "ID of the row, such as i-tuVwxYz", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars,
	}
	cellsParam = pluginsdk.ToolParam{
		Name: "cells", Description: "Values to write, one column=value per line. The column is its ID, such as c-tuVwxYz, or its exact name; Coda reads each value as it would typed into the cell. Calculated, person, email, button, image, attachment and canvas columns are refused",
		Type: pluginsdk.ParamString, Required: true, MaxLength: maxCellsLength, Multiline: true,
	}
)

// ToolSpecs is the plugin's tool manifest. The writes add a row to a table, delete a row add_row made and change cells of a row, each only in a doc the runner allows, and each reports success only once Coda has applied the change. None changes a page, a column, a formula, a doc's sharing or a button; pushing a button is not offered, since a button's action can do anything in the doc and beyond.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:          toolAddRow,
			Version:       1,
			Title:         "Add a row",
			Description:   "Adds one row with the given cell values to a table in an allowed doc, and waits until Coda has applied it. Undone by deleting the row, which only a row this tool added allows.",
			Targets:       []pluginsdk.TargetKind{kindTable},
			Params:        []pluginsdk.ToolParam{docIDParam, tableIDParam, cellsParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteRow,
		},
		{
			// Here as add_row's inverse. It deletes only a row add_row made, proven by the receipt it returned, which nothing else can make.
			Name:        toolDeleteRow,
			Version:     1,
			Title:       "Delete an added row",
			Description: "Deletes a row add_row made in a table of an allowed doc, named by the row and the receipt add_row returned, so it cannot delete anyone else's row. Undone by adding a row with the values its writable columns hold; person and email columns are not restored.",
			Targets:     []pluginsdk.TargetKind{kindRow},
			Params: []pluginsdk.ToolParam{
				docIDParam, tableIDParam, rowIDParam,
				{Name: "receipt", Description: "The receipt add_row returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddRow,
		},
		{
			Name:          toolUpdateRow,
			Version:       1,
			Title:         "Change a row",
			Description:   "Sets cells of a row in a table of an allowed doc to new values, and waits until Coda has applied them. Undone by setting the values the cells held before.",
			Targets:       []pluginsdk.TargetKind{kindRow},
			Params:        []pluginsdk.ToolParam{docIDParam, tableIDParam, rowIDParam, cellsParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateRow,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a doc the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a row add_row did not make with this token.
	ErrNotOurs = errors.New("not added by add_row with this token")
	// ErrState refuses a change the target's state does not allow, such as writing a calculated column.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a table or row the token cannot see.
	ErrNotFound = errors.New("not found")
	// ErrNotApplied is returned when Coda accepted a change but had not applied it in time.
	ErrNotApplied = errors.New("accepted by Coda but not yet applied")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrNotApplied):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusTooManyRequests:
		return status.Error(codes.ResourceExhausted, err.Error())
	case http.StatusBadRequest:
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return err
}

// stringList reads a string list parameter, which arrives as []string in process and as []any across the wire.
func stringList(req pluginsdk.ToolRequest, name string) []string {
	switch v := req.Params[name].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
