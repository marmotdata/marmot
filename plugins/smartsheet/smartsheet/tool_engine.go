package smartsheet

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// commentFooterPrefix starts the line the plugin appends to every comment it posts, naming the task run.
const commentFooterPrefix = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-smartsheet/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin}, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a write only if the sheet is still at the version its plan saw. Smartsheet has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	var b, a json.RawMessage
	var err error
	if before != nil {
		if b, err = json.Marshal(before); err != nil {
			return nil, nil, err
		}
	}
	if after != nil {
		if a, err = json.Marshal(after); err != nil {
			return nil, nil, err
		}
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	sheetID := req.StringParam("sheet_id")
	if !e.config.Tools.writable(sheetID) {
		return nil, fmt.Errorf("sheet %s is %w: allow it in tools.sheets", sheetID, ErrOutOfScope)
	}
	switch req.Tool {
	case toolAddRow:
		return e.addRow(ctx, req, sheetID)
	case toolDeleteRow:
		return e.deleteRow(ctx, req, sheetID)
	case toolUpdateCell:
		return e.updateCell(ctx, req, sheetID)
	case toolAddComment:
		return e.addComment(ctx, req, sheetID)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// precondition is the token a plan carries: the sheet's version, which Smartsheet increments on every change to the sheet.
func precondition(version id) string {
	return "version:" + string(version)
}

// receipt proves a row was made by add_row with this token: an HMAC keyed by the token, over the sheet and row IDs. Nothing without the token can make one, so delete_row cannot be pointed at anyone else's row. A changed token makes older receipts unusable, which only means an old row must be deleted by hand.
func receipt(token, sheetID, rowID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-smartsheet row receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(sheetID + ":" + rowID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

func (e *engine) sheetVersion(ctx context.Context, sheetID string) (id, error) {
	var out struct {
		Version id `json:"version"`
	}
	if err := e.c.get(ctx, "/sheets/"+sheetID+"/version", nil, &out); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return "", fmt.Errorf("sheet %s is %w for this token", sheetID, ErrNotFound)
		}
		return "", err
	}
	if out.Version == "" {
		return "", fmt.Errorf("smartsheet sent no version for sheet %s", sheetID)
	}
	return out.Version, nil
}

// toolRow decodes only what the tools need from a row: its cells' values, never their links, images or people objects.
type toolRow struct {
	ID            id     `json:"id"`
	SheetID       id     `json:"sheetId"`
	Version       id     `json:"version"`
	RowNumber     int    `json:"rowNumber"`
	LockedForUser bool   `json:"lockedForUser"`
	Cells         []cell `json:"cells"`
}

func (r *toolRow) cell(columnID string) *cell {
	for i := range r.Cells {
		if string(r.Cells[i].ColumnID) == columnID {
			return &r.Cells[i]
		}
	}
	return nil
}

func (e *engine) readRow(ctx context.Context, sheetID, rowID string) (*toolRow, error) {
	var r toolRow
	if err := e.c.get(ctx, "/sheets/"+sheetID+"/rows/"+rowID, nil, &r); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("row %s of sheet %s is %w for this token", rowID, sheetID, ErrNotFound)
		}
		return nil, err
	}
	if string(r.ID) != rowID || (r.SheetID != "" && string(r.SheetID) != sheetID) {
		return nil, fmt.Errorf("row %s of sheet %s is %w for this token", rowID, sheetID, ErrNotFound)
	}
	if r.Version == "" {
		v, err := e.sheetVersion(ctx, sheetID)
		if err != nil {
			return nil, err
		}
		r.Version = v
	}
	return &r, nil
}

// writableColumn refuses a column the tools never write: people, formulas, system values, values that need objects and columns locked for the token's user.
func writableColumn(c *column) error {
	name := oneLine(c.Title)
	switch {
	case c.contact():
		return fmt.Errorf("column %q holds contacts, which tools never write: %w", name, ErrState)
	case c.SystemColumnType != "":
		return fmt.Errorf("column %q is a %s system column, which Smartsheet fills itself: %w", name, oneLine(c.SystemColumnType), ErrState)
	case strings.TrimSpace(c.Formula) != "":
		return fmt.Errorf("column %q is filled by a column formula: %w", name, ErrState)
	case c.Type == colMultiPick || c.Type == colPredecessor:
		return fmt.Errorf("column %q is a %s column, which tools do not write: %w", name, c.Type, ErrState)
	case c.LockedForUser:
		return fmt.Errorf("column %q is locked for the token's user: %w", name, ErrState)
	}
	return nil
}

// cellValue turns the text a tool was given into the value Smartsheet takes for the column.
func cellValue(c *column, text string) (any, error) {
	if c.Type == colCheckbox {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "true":
			return true, nil
		case "false", "":
			return false, nil
		}
		return nil, fmt.Errorf("column %q is a checkbox, which takes true or false: %w", oneLine(c.Title), ErrState)
	}
	if c.Type == colPicklist && text != "" && len(c.Options) > 0 && !slices.Contains(c.Options, text) {
		return nil, fmt.Errorf("column %q has no option %q; the tool never adds options: %w", oneLine(c.Title), text, ErrState)
	}
	return text, nil
}

func columnByID(cols []column, columnID string) *column {
	for i := range cols {
		if string(cols[i].ID) == columnID {
			return &cols[i]
		}
	}
	return nil
}

// cellsParam reads add_row's cells, one column ID, an equals sign and a value per line, as column IDs and values in order.
func cellsParam(req pluginsdk.ToolRequest) ([][2]string, error) {
	var out [][2]string
	for _, line := range strings.Split(req.StringParam("cells"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		colID, value, ok := strings.Cut(line, "=")
		colID = strings.TrimSpace(colID)
		if !ok || !idPattern.MatchString(colID) {
			return nil, fmt.Errorf("line %q is not a column ID, an equals sign and a value: %w", capText(line, 64), ErrState)
		}
		value = strings.TrimSpace(strings.ReplaceAll(value, "\t", " "))
		if len(value) > maxCellValue {
			return nil, fmt.Errorf("the value for column %s is over %d bytes: %w", colID, maxCellValue, ErrState)
		}
		if slices.ContainsFunc(out, func(c [2]string) bool { return c[0] == colID }) {
			return nil, fmt.Errorf("column %s is given twice: %w", colID, ErrState)
		}
		if len(out) == maxCells {
			return nil, fmt.Errorf("a row takes at most %d cells: %w", maxCells, ErrState)
		}
		out = append(out, [2]string{colID, value})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cells is empty: %w", ErrState)
	}
	return out, nil
}

type cellWrite struct {
	ColumnID json.Number `json:"columnId"`
	Value    any         `json:"value"`
	Strict   bool        `json:"strict"`
}

func (e *engine) addRow(ctx context.Context, req pluginsdk.ToolRequest, sheetID string) (*prepared, error) {
	given, err := cellsParam(req)
	if err != nil {
		return nil, err
	}
	cols, err := e.columns(ctx, sheetID)
	if err != nil {
		return nil, err
	}
	version, err := e.sheetVersion(ctx, sheetID)
	if err != nil {
		return nil, err
	}
	var writes []cellWrite
	after := map[string]string{}
	for _, g := range given {
		col := columnByID(cols, g[0])
		if col == nil {
			return nil, fmt.Errorf("sheet %s has no column %s: %w", sheetID, g[0], ErrNotFound)
		}
		if err := writableColumn(col); err != nil {
			return nil, err
		}
		v, err := cellValue(col, g[1])
		if err != nil {
			return nil, err
		}
		// strict false lets Smartsheet read a number or a date out of the text, as it does for typed input.
		writes = append(writes, cellWrite{ColumnID: number(g[0]), Value: v, Strict: false})
		after[oneLine(col.Title)] = g[1]
	}
	p := &prepared{
		target:       "sheet/" + sheetID,
		kind:         kindSheet,
		summary:      fmt.Sprintf("Add a row with %d cells at the bottom of sheet %s", len(writes), sheetID),
		after:        after,
		precondition: precondition(version),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res struct {
			Result []struct {
				ID        id  `json:"id"`
				RowNumber int `json:"rowNumber"`
			} `json:"result"`
		}
		body := []map[string]any{{"toBottom": true, "cells": writes}}
		if err := e.c.write(ctx, http.MethodPost, "/sheets/"+sheetID+"/rows", nil, body, &res); err != nil {
			return nil, nil, err
		}
		if len(res.Result) != 1 || !res.Result[0].ID.valid() {
			return nil, nil, fmt.Errorf("smartsheet did not return the row it added to sheet %s", sheetID)
		}
		rowID := string(res.Result[0].ID)
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteRow, Params: map[string]any{"sheet_id": sheetID, "row_id": rowID, "receipt": receipt(e.c.token, sheetID, rowID)}}
		return map[string]any{"row_id": rowID, "row_number": res.Result[0].RowNumber, "cells": after}, undo, nil
	}
	return p, nil
}

func (e *engine) columns(ctx context.Context, sheetID string) ([]column, error) {
	cols, err := listColumns(ctx, e.c, sheetID)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("sheet %s is %w for this token", sheetID, ErrNotFound)
		}
		return nil, err
	}
	return cols, nil
}

func (e *engine) deleteRow(ctx context.Context, req pluginsdk.ToolRequest, sheetID string) (*prepared, error) {
	rowID := req.StringParam("row_id")
	// The receipt is checked before anything is read, so a row the tools did not add is never looked at.
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.c.token, sheetID, rowID))) {
		return nil, fmt.Errorf("row %s is %w: the receipt does not match", rowID, ErrNotOurs)
	}
	cols, err := e.columns(ctx, sheetID)
	if err != nil {
		return nil, err
	}
	r, err := e.readRow(ctx, sheetID, rowID)
	if err != nil {
		return nil, err
	}
	// The undo re-adds the values of the columns tools may write; anything else in the row is not kept.
	before := map[string]string{}
	var cells []string
	for i := range cols {
		col := &cols[i]
		if writableColumn(col) != nil {
			continue
		}
		cl := r.cell(string(col.ID))
		if cl == nil || cl.Formula != "" {
			continue
		}
		// Tool values are one line, so line breaks become spaces.
		v := oneLine(valueText(cl.Value))
		if v == "" {
			continue
		}
		v = capText(v, maxCellValue)
		before[oneLine(col.Title)] = v
		if len(cells) < maxCells {
			cells = append(cells, string(col.ID)+"="+v)
		}
	}
	p := &prepared{
		target:       "row/" + sheetID + "/" + rowID,
		kind:         kindRow,
		summary:      fmt.Sprintf("Delete row %d of sheet %s", r.RowNumber, sheetID),
		before:       before,
		precondition: precondition(r.Version),
		warnings:     []string{"Undoing adds a new row with the same values at the bottom of the sheet; its row ID, position, comments and attachments are not restored."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		q := url.Values{"ids": {rowID}, "ignoreRowsNotFound": {"false"}}
		if err := e.c.write(ctx, http.MethodDelete, "/sheets/"+sheetID+"/rows", q, nil, nil); err != nil {
			return nil, nil, err
		}
		var undo *pluginsdk.ToolRequest
		if len(cells) > 0 {
			undo = &pluginsdk.ToolRequest{Tool: toolAddRow, Params: map[string]any{"sheet_id": sheetID, "cells": strings.Join(cells, "\n")}}
		}
		return map[string]string{"deleted": rowID}, undo, nil
	}
	return p, nil
}

func (e *engine) updateCell(ctx context.Context, req pluginsdk.ToolRequest, sheetID string) (*prepared, error) {
	rowID, columnID, text := req.StringParam("row_id"), req.StringParam("column_id"), req.StringParam("value")
	cols, err := e.columns(ctx, sheetID)
	if err != nil {
		return nil, err
	}
	col := columnByID(cols, columnID)
	if col == nil {
		return nil, fmt.Errorf("sheet %s has no column %s: %w", sheetID, columnID, ErrNotFound)
	}
	if err := writableColumn(col); err != nil {
		return nil, err
	}
	value, err := cellValue(col, text)
	if err != nil {
		return nil, err
	}
	r, err := e.readRow(ctx, sheetID, rowID)
	if err != nil {
		return nil, err
	}
	if r.LockedForUser {
		return nil, fmt.Errorf("row %s is locked for the token's user: %w", rowID, ErrState)
	}
	previous := ""
	if cl := r.cell(columnID); cl != nil {
		if cl.Formula != "" {
			return nil, fmt.Errorf("the cell in column %q holds a formula, which tools never overwrite: %w", oneLine(col.Title), ErrState)
		}
		previous = valueText(cl.Value)
	}
	if col.Type == colCheckbox && previous == "" {
		previous = "false"
	}
	if previous == fmt.Sprint(value) {
		return nil, fmt.Errorf("the cell in column %q already holds that value: %w", oneLine(col.Title), ErrState)
	}
	p := &prepared{
		target:       "cell/" + sheetID + "/" + rowID + "/" + columnID,
		kind:         kindCell,
		summary:      fmt.Sprintf("Change the %q cell of row %d in sheet %s", oneLine(col.Title), r.RowNumber, sheetID),
		before:       map[string]string{"value": previous},
		after:        map[string]string{"value": text},
		precondition: precondition(r.Version),
	}
	restore := capText(oneLine(previous), maxCellValue)
	if restore != previous {
		p.warnings = append(p.warnings, "The previous value has line breaks or is longer than the tool takes, so undoing restores it on one line or only its start.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := []map[string]any{{"id": number(rowID), "cells": []cellWrite{{ColumnID: number(columnID), Value: value, Strict: false}}}}
		if err := e.c.write(ctx, http.MethodPut, "/sheets/"+sheetID+"/rows", nil, body, nil); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUpdateCell, Params: map[string]any{"sheet_id": sheetID, "row_id": rowID, "column_id": columnID, "value": restore}}
		return map[string]string{"value": text}, undo, nil
	}
	return p, nil
}

func (e *engine) addComment(ctx context.Context, req pluginsdk.ToolRequest, sheetID string) (*prepared, error) {
	rowID := req.StringParam("row_id")
	var version id
	target, kind, path, where := "sheet/"+sheetID, kindSheet, "/sheets/"+sheetID+"/discussions", "sheet "+sheetID
	if rowID != "" {
		r, err := e.readRow(ctx, sheetID, rowID)
		if err != nil {
			return nil, err
		}
		version = r.Version
		target, kind, path = "row/"+sheetID+"/"+rowID, kindRow, "/sheets/"+sheetID+"/rows/"+rowID+"/discussions"
		where = fmt.Sprintf("row %d of sheet %s", r.RowNumber, sheetID)
	} else {
		v, err := e.sheetVersion(ctx, sheetID)
		if err != nil {
			return nil, err
		}
		version = v
	}
	text := strings.TrimSpace(req.StringParam("body")) + commentFooterPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
	p := &prepared{
		target:       target,
		kind:         kind,
		summary:      "Comment on " + where,
		after:        map[string]string{"comment": text},
		precondition: precondition(version),
		warnings:     []string{"Smartsheet may notify people who follow the sheet of the comment."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res struct {
			Result struct {
				ID id `json:"id"`
			} `json:"result"`
		}
		if err := e.c.write(ctx, http.MethodPost, path, nil, map[string]any{"comment": map[string]any{"text": text}}, &res); err != nil {
			return nil, nil, err
		}
		return map[string]string{"discussion_id": string(res.Result.ID), "comment": text}, nil, nil
	}
	return p, nil
}
