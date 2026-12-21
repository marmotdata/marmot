package smartsheet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the token itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Sheets []string `json:"sheets,omitempty" label:"Sheets tools may change" description:"IDs of the sheets tools may add rows to, delete their own rows from, change cells in and comment on. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	if len(c.Sheets) > maxConfigListSize {
		return fmt.Errorf("tools.sheets takes at most %d IDs", maxConfigListSize)
	}
	for _, s := range c.Sheets {
		if !idPattern.MatchString(s) {
			return fmt.Errorf("tools.sheets: %q is not a Smartsheet sheet ID", s)
		}
	}
	return nil
}

func (c *ToolsConfig) writable(sheetID string) bool {
	return slices.Contains(c.Sheets, sheetID)
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindSheet pluginsdk.TargetKind = "smartsheet/sheet"
	kindRow   pluginsdk.TargetKind = "smartsheet/row"
	kindCell  pluginsdk.TargetKind = "smartsheet/cell"
)

// Tool names and bounds.
const (
	toolAddRow       = "add_row"
	toolDeleteRow    = "delete_row"
	toolUpdateCell   = "update_cell"
	toolAddComment   = "add_comment"
	idChars          = `[1-9][0-9]{0,18}`
	maxCells         = 50
	maxCellValue     = 4000
	maxCellsLength   = 16 << 10
	maxCommentLength = 4096
	receiptHexLen    = 32
)

func idParam(name, description string, required bool) pluginsdk.ToolParam {
	return pluginsdk.ToolParam{Name: name, Description: description, Type: pluginsdk.ParamString, Required: required, MaxLength: 19, Pattern: idChars}
}

var (
	sheetIDParam = idParam("sheet_id", "Smartsheet sheet ID, shown under the sheet's properties in Smartsheet", true)
	rowIDParam   = idParam("row_id", "Smartsheet row ID", true)
)

// ToolSpecs is the plugin's tool manifest. The writes add and delete the plugin's own rows, change one cell and comment, each only in a sheet the runner allows. None changes a column, a sheet's settings, sharing, an attachment or another person's row other than by the one cell update_cell names.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddRow,
			Version:     1,
			Title:       "Add a row",
			Description: "Adds a row at the bottom of an allowed sheet with the given cell values. Contact, formula, system, multi-select and predecessor columns are refused. Undone by deleting the row, which only a row this tool added allows.",
			Targets:     []pluginsdk.TargetKind{kindSheet},
			Params: []pluginsdk.ToolParam{
				sheetIDParam,
				{Name: "cells", Description: "Cells to fill, one per line, each written as the column ID, an equals sign and the value, such as 4583173393803140=Open. A checkbox takes true or false", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCellsLength, Multiline: true},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteRow,
		},
		{
			// Here as add_row's inverse. It deletes only a row add_row made, proven by the receipt it returned, which nothing else can make.
			Name:        toolDeleteRow,
			Version:     1,
			Title:       "Delete an added row",
			Description: "Deletes a row add_row made in an allowed sheet, named by the row and the receipt add_row returned, so it cannot delete anyone else's row. A row added before the token changed must be deleted in Smartsheet. Undone by adding a row with the same values at the bottom of the sheet.",
			Targets:     []pluginsdk.TargetKind{kindRow},
			Params: []pluginsdk.ToolParam{
				sheetIDParam, rowIDParam,
				{Name: "receipt", Description: "The receipt add_row returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddRow,
		},
		{
			Name:        toolUpdateCell,
			Version:     1,
			Title:       "Change a cell",
			Description: "Sets the value of one cell in an allowed sheet. Contact, formula, system, multi-select and predecessor columns and cells holding a formula are refused. Undone by setting the value the cell had before.",
			Targets:     []pluginsdk.TargetKind{kindCell},
			Params: []pluginsdk.ToolParam{
				sheetIDParam, rowIDParam,
				idParam("column_id", "Smartsheet column ID of the cell", true),
				{Name: "value", Description: "Value to set. A checkbox takes true or false. Leave empty to clear the cell", Type: pluginsdk.ParamString, MaxLength: maxCellValue},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUpdateCell,
		},
		{
			Name:        toolAddComment,
			Version:     1,
			Title:       "Comment on a sheet or row",
			Description: "Starts a discussion with a plain-text comment on a row of an allowed sheet, or on the sheet itself when no row is given, ending in a line naming the task run. Smartsheet may notify people following the sheet, which cannot be taken back.",
			Targets:     []pluginsdk.TargetKind{kindSheet, kindRow},
			Params: []pluginsdk.ToolParam{
				sheetIDParam,
				idParam("row_id", "Smartsheet row ID to comment on. Leave empty to comment on the sheet", false),
				{Name: "body", Description: "Text of the comment. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentLength, Multiline: true},
			},
			// Irreversible, so at least costly: the SDK refuses a lower tier for a change that cannot be taken back, and the notifications it sends cannot be recalled.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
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
	// ErrStale is returned when the sheet changed after the tool was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a sheet the runner's config does not let tools change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotOurs is returned for a row add_row did not make with this token.
	ErrNotOurs = errors.New("not added by add_row with this token")
	// ErrState refuses a change the target's state does not allow, such as writing to a formula column.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a sheet, row or column the token cannot see.
	ErrNotFound = errors.New("not found")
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
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusTooManyRequests:
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	return err
}
