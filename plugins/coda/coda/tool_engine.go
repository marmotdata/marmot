package coda

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// mutationPoll is the first wait between polls of a change's status; it doubles up to maxMutationPoll.
	mutationPoll    = time.Second
	maxMutationPoll = 8 * time.Second
	// mutationTimeout bounds the wait for Coda to apply a change.
	mutationTimeout = time.Minute
)

// writableFormats are the column formats tools write. Their simple values can be written back as text, so a change can be undone; person and email columns are left out so no tool reads or shows who is in them.
var writableFormats = map[string]bool{
	"text": true, "number": true, "percent": true, "currency": true, "date": true, "dateTime": true, "time": true,
	"duration": true, "link": true, "slider": true, "scale": true, "checkbox": true, "select": true, "lookup": true,
}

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
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-coda/tools (origin %s)", origin))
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
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, warnings []string, err error)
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

// Execute runs a write only if its target is still in the state its plan saw. Coda has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w", p.target, ErrStale)
	}
	afterState, undo, warnings, err := p.run(ctx)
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
		Before: before, After: after, Undo: undo, Warnings: append(p.warnings, warnings...),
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
	switch req.Tool {
	case toolAddRow:
		return e.addRow(ctx, req)
	case toolDeleteRow:
		return e.deleteRow(ctx, req)
	case toolUpdateRow:
		return e.updateRow(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// digest is a short, opaque precondition over parts.
func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// receipt proves a row was added by add_row with this token: an HMAC keyed by the token, over the doc, table and row. Nothing without the token can make one, so delete_row cannot be pointed at anyone else's row. A changed token makes older receipts unusable, which only means an old row must be deleted in Coda.
func receipt(token, docID, tableID, rowID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-coda row receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(docID + "/" + tableID + "/" + rowID))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

// toolTable is a base table in an allowed doc, with its columns.
type toolTable struct {
	docID   string
	t       *table
	columns []column
}

func (tt *toolTable) path() string {
	return docPath(tt.docID) + "/tables/" + pathID(tt.t.ID)
}

func (tt *toolTable) name() string { return nameOr(tt.t.Name, tt.t.ID) }

// scopedTable reads a table in an allowed doc and refuses a view, which Coda does not add rows to.
func (e *engine) scopedTable(ctx context.Context, docID, tableID string) (*toolTable, error) {
	if !e.config.Tools.writable(docID) {
		return nil, fmt.Errorf("doc %s is %w: allow it in tools.docs", docID, ErrOutOfScope)
	}
	if err := visible(ctx, e.c, e.config, docID, fmt.Errorf("table %s of doc %s is %w for this token", tableID, docID, ErrNotFound)); err != nil {
		return nil, err
	}
	t, err := readTable(ctx, e.c, docID, tableID)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("table %s of doc %s is %w for this token", tableID, docID, ErrNotFound)
		}
		return nil, err
	}
	if t.ID != tableID {
		return nil, fmt.Errorf("table %s of doc %s is %w for this token", tableID, docID, ErrNotFound)
	}
	if t.TableType == "view" {
		return nil, fmt.Errorf("%s is a view; name its table instead: %w", tableID, ErrState)
	}
	cols, err := readColumns(ctx, e.c, docID, tableID)
	if err != nil {
		return nil, err
	}
	return &toolTable{docID: docID, t: t, columns: cols}, nil
}

// cellEdit is one resolved cell to write.
type cellEdit struct {
	col   column
	value string
}

// cellLines splits the cells parameter into its non-empty lines.
func cellLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// resolveCells reads column=value items and checks each against the table's columns.
func (tt *toolTable) resolveCells(items []string) ([]cellEdit, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("cells: name at least one column=value: %w", ErrState)
	}
	if len(items) > maxCells {
		return nil, fmt.Errorf("cells: at most %d lines: %w", maxCells, ErrState)
	}
	var out []cellEdit
	seen := map[string]bool{}
	for i, item := range items {
		key, value, ok := strings.Cut(item, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("cells item %d is not column=value: %w", i+1, ErrState)
		}
		col := tt.column(key)
		if col == nil {
			return nil, fmt.Errorf("table %q has no column %q: %w", tt.name(), oneLine(key), ErrState)
		}
		if seen[col.ID] {
			return nil, fmt.Errorf("column %q is named twice: %w", oneLine(col.Name), ErrState)
		}
		seen[col.ID] = true
		if col.Calculated {
			return nil, fmt.Errorf("column %q is calculated by a formula and cannot be written: %w", oneLine(col.Name), ErrState)
		}
		if !writableFormats[col.Format.Type] {
			return nil, fmt.Errorf("column %q is a %s column, which tools do not write: %w", oneLine(col.Name), col.Format.Type, ErrState)
		}
		out = append(out, cellEdit{col: *col, value: strings.TrimSpace(value)})
	}
	return out, nil
}

// column finds a column by ID, then by exact name.
func (tt *toolTable) column(key string) *column {
	for i := range tt.columns {
		if tt.columns[i].ID == key {
			return &tt.columns[i]
		}
	}
	for i := range tt.columns {
		if oneLine(tt.columns[i].Name) == key {
			return &tt.columns[i]
		}
	}
	return nil
}

func (tt *toolTable) schemaDigest() string {
	parts := []string{tt.t.UpdatedAt}
	for _, c := range tt.columns {
		parts = append(parts, c.ID, c.Format.Type, strconv.FormatBool(c.Calculated))
	}
	return digest(parts...)
}

func cellsBody(cells []cellEdit) []map[string]string {
	out := make([]map[string]string, 0, len(cells))
	for _, c := range cells {
		out = append(out, map[string]string{"column": c.col.ID, "value": c.value})
	}
	return out
}

func cellsShown(cells []cellEdit) map[string]string {
	out := map[string]string{}
	for _, c := range cells {
		out[oneLine(c.col.Name)] = c.value
	}
	return out
}

// toolRow decodes only what the tools need from a row, with its values in Coda's simple format.
type toolRow struct {
	ID        string                     `json:"id"`
	Name      string                     `json:"name"`
	UpdatedAt string                     `json:"updatedAt"`
	Values    map[string]json.RawMessage `json:"values"`
}

func (e *engine) readRow(ctx context.Context, tt *toolTable, rowID string) (*toolRow, error) {
	var r toolRow
	if err := e.c.get(ctx, tt.path()+"/rows/"+pathID(rowID), url.Values{"valueFormat": {"simple"}}, &r); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("row %s of table %s is %w for this token", rowID, tt.t.ID, ErrNotFound)
		}
		return nil, err
	}
	if r.ID != rowID {
		return nil, fmt.Errorf("row %s of table %s is %w for this token", rowID, tt.t.ID, ErrNotFound)
	}
	return &r, nil
}

// valueText writes a simple-format value as the text that sets it again.
func valueText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return string(raw)
}

// restorable says whether a value fits on a column=value line of an undo.
func restorable(col column, value string) bool {
	return len(col.ID)+1+len(value) <= pluginsdk.MaxStringParamLength && stripControl(value) == value && !strings.ContainsAny(value, "\n\t") && strings.TrimSpace(value) == value
}

// waitMutation polls Coda until it reports a change applied. Coda queues every write and answers with a request ID; until the status says completed the change may still fail.
func (e *engine) waitMutation(ctx context.Context, requestID string) ([]string, error) {
	if requestID == "" {
		return nil, fmt.Errorf("coda returned no request ID for the change, so it cannot be confirmed: %w", ErrNotApplied)
	}
	wait := mutationPoll
	deadline := e.c.now().Add(mutationTimeout)
	for {
		var st struct {
			Completed bool   `json:"completed"`
			Warning   string `json:"warning"`
		}
		err := e.c.get(ctx, "/mutationStatus/"+pathID(requestID), nil, &st)
		switch {
		case err == nil && st.Completed:
			if w := capText(oneLine(st.Warning), maxErrorMessage); w != "" {
				return []string{"Coda applied the change with a warning: " + w}, nil
			}
			return nil, nil
		case err != nil && statusOf(err) != http.StatusNotFound:
			// A status Coda has not recorded yet answers 404, which is waited out like an incomplete one.
			return nil, fmt.Errorf("checking change %s: %w", requestID, err)
		}
		if e.c.now().After(deadline) {
			return nil, fmt.Errorf("change %s was %w after %s", requestID, ErrNotApplied, mutationTimeout)
		}
		if err := e.c.sleep(ctx, wait); err != nil {
			return nil, err
		}
		wait = min(wait*2, maxMutationPoll)
	}
}

func (e *engine) addRow(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	docID, tableID := req.StringParam("doc_id"), req.StringParam("table_id")
	tt, err := e.scopedTable(ctx, docID, tableID)
	if err != nil {
		return nil, err
	}
	cells, err := tt.resolveCells(cellLines(req.StringParam("cells")))
	if err != nil {
		return nil, err
	}
	p := &prepared{
		target:       "table/" + docID + "/" + tableID,
		kind:         kindTable,
		summary:      fmt.Sprintf("Add a row to table %q of doc %s", tt.name(), docID),
		after:        map[string]any{"cells": cellsShown(cells)},
		precondition: "table:" + tt.schemaDigest(),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		var res struct {
			RequestID   string   `json:"requestId"`
			AddedRowIDs []string `json:"addedRowIds"`
		}
		body := map[string]any{"rows": []any{map[string]any{"cells": cellsBody(cells)}}}
		if err := e.c.write(ctx, http.MethodPost, tt.path()+"/rows", nil, body, &res); err != nil {
			return nil, nil, nil, err
		}
		if len(res.AddedRowIDs) != 1 || !idPattern.MatchString(res.AddedRowIDs[0]) {
			return nil, nil, nil, fmt.Errorf("coda did not say which row it added to table %s", tableID)
		}
		rowID := res.AddedRowIDs[0]
		rcpt := receipt(e.c.token, docID, tableID, rowID)
		warnings, err := e.waitMutation(ctx, res.RequestID)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("adding row %s (receipt %s) to table %s: %w", rowID, rcpt, tableID, err)
		}
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteRow, Params: map[string]any{"doc_id": docID, "table_id": tableID, "row_id": rowID, "receipt": rcpt}}
		return map[string]any{"row_id": rowID, "cells": cellsShown(cells)}, undo, warnings, nil
	}
	return p, nil
}

func (e *engine) deleteRow(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	docID, tableID, rowID := req.StringParam("doc_id"), req.StringParam("table_id"), req.StringParam("row_id")
	// The receipt is checked before anything is read, so a row the tools did not add is never looked at.
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.c.token, docID, tableID, rowID))) {
		return nil, fmt.Errorf("row %s is %w: the receipt does not match", rowID, ErrNotOurs)
	}
	tt, err := e.scopedTable(ctx, docID, tableID)
	if err != nil {
		return nil, err
	}
	r, err := e.readRow(ctx, tt, rowID)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	var restore []string
	skipped := false
	for _, c := range tt.columns {
		if c.Calculated || !writableFormats[c.Format.Type] {
			continue
		}
		v := valueText(r.Values[c.ID])
		if v == "" {
			continue
		}
		before[oneLine(c.Name)] = v
		if restorable(c, v) && len(restore) < maxCells {
			restore = append(restore, c.ID+"="+v)
		} else {
			skipped = true
		}
	}
	sort.Strings(restore)
	p := &prepared{
		target:       "row/" + docID + "/" + tableID + "/" + rowID,
		kind:         kindRow,
		summary:      fmt.Sprintf("Delete row %q from table %q of doc %s", oneLine(r.Name), tt.name(), docID),
		before:       map[string]any{"cells": before},
		precondition: "row:" + digest(r.UpdatedAt),
		warnings:     []string{"Undoing adds a new row with the values of the row's writable columns; person, email and calculated columns are not restored."},
	}
	if skipped {
		p.warnings = append(p.warnings, "Some values are too long or span lines, so undoing does not restore them.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		var res struct {
			RequestID string `json:"requestId"`
		}
		if err := e.c.write(ctx, http.MethodDelete, tt.path()+"/rows/"+pathID(rowID), nil, nil, &res); err != nil {
			return nil, nil, nil, err
		}
		warnings, err := e.waitMutation(ctx, res.RequestID)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("deleting row %s of table %s: %w", rowID, tableID, err)
		}
		var undo *pluginsdk.ToolRequest
		if len(restore) > 0 {
			undo = &pluginsdk.ToolRequest{Tool: toolAddRow, Params: map[string]any{"doc_id": docID, "table_id": tableID, "cells": strings.Join(restore, "\n")}}
		} else {
			warnings = append(warnings, "The row held no value a tool can write back, so there is no undo.")
		}
		return map[string]string{"deleted": rowID}, undo, warnings, nil
	}
	return p, nil
}

func (e *engine) updateRow(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	docID, tableID, rowID := req.StringParam("doc_id"), req.StringParam("table_id"), req.StringParam("row_id")
	tt, err := e.scopedTable(ctx, docID, tableID)
	if err != nil {
		return nil, err
	}
	cells, err := tt.resolveCells(cellLines(req.StringParam("cells")))
	if err != nil {
		return nil, err
	}
	r, err := e.readRow(ctx, tt, rowID)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	parts := []string{r.UpdatedAt}
	var restore []string
	changed := false
	for _, c := range cells {
		prev := valueText(r.Values[c.col.ID])
		if !restorable(c.col, prev) {
			return nil, fmt.Errorf("column %q holds a value too long or spanning lines for an undo to restore, so the tool does not change it: %w", oneLine(c.col.Name), ErrState)
		}
		before[oneLine(c.col.Name)] = prev
		parts = append(parts, c.col.ID, prev)
		restore = append(restore, c.col.ID+"="+prev)
		if prev != c.value {
			changed = true
		}
	}
	if !changed {
		return nil, fmt.Errorf("row %s already holds these values: %w", rowID, ErrState)
	}
	p := &prepared{
		target:       "row/" + docID + "/" + tableID + "/" + rowID,
		kind:         kindRow,
		summary:      fmt.Sprintf("Change %d cell(s) of row %q in table %q of doc %s", len(cells), oneLine(r.Name), tt.name(), docID),
		before:       map[string]any{"cells": before},
		after:        map[string]any{"cells": cellsShown(cells)},
		precondition: "row:" + digest(parts...),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, []string, error) {
		var res struct {
			RequestID string `json:"requestId"`
		}
		body := map[string]any{"row": map[string]any{"cells": cellsBody(cells)}}
		if err := e.c.write(ctx, http.MethodPut, tt.path()+"/rows/"+pathID(rowID), nil, body, &res); err != nil {
			return nil, nil, nil, err
		}
		warnings, err := e.waitMutation(ctx, res.RequestID)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("changing row %s of table %s: %w", rowID, tableID, err)
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUpdateRow, Params: map[string]any{"doc_id": docID, "table_id": tableID, "row_id": rowID, "cells": strings.Join(restore, "\n")}}
		return map[string]any{"cells": cellsShown(cells)}, undo, warnings, nil
	}
	return p, nil
}
