package coda

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	previewRows = 10
	// maxCellBytes caps one previewed cell.
	maxCellBytes = 1024
)

// FetchSampleData previews a table or view: its first ten rows in Coda's own order, with cell values in Coda's simple format and one column per column of the table, leaving out person and email columns. It runs only when the config turns the preview on.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	if !config.EnablePreview {
		return nil, nil, status.Error(codes.FailedPrecondition, "the row preview is off for this pipeline; turn on enable_preview to read rows")
	}
	if a == nil || (a.Type != tableType && a.Type != viewType) {
		return nil, nil, status.Error(codes.InvalidArgument, "only Coda tables and views can be previewed")
	}
	docID, _ := a.Metadata["doc_id"].(string)
	tableID, _ := a.Metadata["table_id"].(string)
	// A view shows its table's columns, so they are read from the table and the rows from the view.
	columnsOf := tableID
	if a.Type == viewType {
		tableID, _ = a.Metadata["view_id"].(string)
	}
	if !idPattern.MatchString(docID) || !idPattern.MatchString(tableID) || !idPattern.MatchString(columnsOf) {
		return nil, nil, status.Error(codes.InvalidArgument, "the asset names no Coda table")
	}
	if len(config.Docs) > 0 && !slices.Contains(config.Docs, docID) {
		return nil, nil, status.Errorf(codes.PermissionDenied, "doc %s is not one this pipeline catalogs", docID)
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-coda/preview")
	if err != nil {
		return nil, nil, err
	}
	if err := visible(ctx, c, config, docID, status.Errorf(codes.NotFound, "doc %s is not one the token can reach", docID)); err != nil {
		return nil, nil, wireError(err)
	}
	cols, err := readColumns(ctx, c, docID, columnsOf)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	var ids []string
	for _, col := range cols {
		if col.Format.Type == formatPerson || col.Format.Type == formatEmail {
			continue
		}
		if n := oneLine(col.Name); n != "" {
			names = append(names, n)
			ids = append(ids, col.ID)
		}
	}
	q := url.Values{}
	q.Set("limit", strconv.Itoa(previewRows))
	q.Set("valueFormat", "simple")
	var out struct {
		Items []struct {
			Values map[string]json.RawMessage `json:"values"`
		} `json:"items"`
	}
	if err := c.get(ctx, docPath(docID)+"/tables/"+pathID(tableID)+"/rows", q, &out); err != nil {
		return nil, nil, fmt.Errorf("reading rows of Coda table %s of doc %s: %w", tableID, docID, err)
	}
	rows := make([][]any, 0, previewRows)
	for _, r := range out.Items {
		if len(rows) == previewRows {
			break
		}
		row := make([]any, len(ids))
		for j, id := range ids {
			row[j] = cell(r.Values[id])
		}
		rows = append(rows, row)
	}
	return names, rows, nil
}

// cell turns one simple-format value into a preview value: a string, number or boolean as it is, anything else as capped JSON.
func cell(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	switch x := v.(type) {
	case string:
		return capText(stripControl(x), maxCellBytes)
	case float64, bool:
		return x
	}
	return capText(string(raw), maxCellBytes)
}
