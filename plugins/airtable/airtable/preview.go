package airtable

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	previewRows = 10
	// maxCellBytes caps one previewed cell.
	maxCellBytes = 1024
)

// FetchSampleData previews a table: its first ten records, as Airtable returns them unsorted, with one column per field in the table's field order. It runs only when the config turns the preview on, which is also when the connection asks for data.records:read. People in collaborator fields show by name and attachments by file name, never by email or URL.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	if !config.EnablePreview {
		return nil, nil, status.Error(codes.FailedPrecondition, "the record preview is off for this pipeline; turn on enable_preview to read records")
	}
	if a == nil || a.Type != tableType {
		return nil, nil, status.Error(codes.InvalidArgument, "only Airtable tables can be previewed")
	}
	baseID, _ := a.Metadata["base_id"].(string)
	tableID, _ := a.Metadata["table_id"].(string)
	if !baseIDPattern.MatchString(baseID) || !tableIDPattern.MatchString(tableID) {
		return nil, nil, status.Error(codes.InvalidArgument, "the asset names no Airtable table")
	}
	if len(config.Bases) > 0 && !slices.Contains(config.Bases, baseID) {
		return nil, nil, status.Errorf(codes.PermissionDenied, "base %s is not one this pipeline catalogs", baseID)
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-airtable/preview")
	if err != nil {
		return nil, nil, err
	}
	tables, err := readTables(ctx, c, baseID)
	if err != nil {
		return nil, nil, err
	}
	i := slices.IndexFunc(tables, func(t table) bool { return t.ID == tableID })
	if i < 0 {
		return nil, nil, status.Errorf(codes.NotFound, "base %s has no table %s", baseID, tableID)
	}
	t := &tables[i]

	q := url.Values{}
	q.Set("maxRecords", strconv.Itoa(previewRows))
	q.Set("pageSize", strconv.Itoa(previewRows))
	q.Set("returnFieldsByFieldId", "true")
	var out struct {
		Records []struct {
			Fields map[string]json.RawMessage `json:"fields"`
		} `json:"records"`
	}
	if err := c.get(ctx, "/v0/"+url.PathEscape(baseID)+"/"+url.PathEscape(tableID), q, &out); err != nil {
		return nil, nil, fmt.Errorf("reading records of Airtable table %s: %w", tableID, err)
	}

	var cols []string
	var fields []field
	for _, f := range t.Fields {
		if n := oneLine(f.Name); n != "" {
			cols = append(cols, n)
			fields = append(fields, f)
		}
	}
	rows := make([][]any, 0, len(out.Records))
	for _, r := range out.Records {
		if len(rows) == previewRows {
			break
		}
		row := make([]any, len(fields))
		for j, f := range fields {
			row[j] = cell(f.Type, r.Fields[f.ID])
		}
		rows = append(rows, row)
	}
	return cols, rows, nil
}

// cell turns one cell into a preview value: a string, number or boolean as it is, people by name, attachments by file name and anything else as capped JSON.
func cell(fieldType string, raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	switch fieldType {
	case typeCollaborator, typeCollaborators, typeCreatedBy, typeModifiedBy:
		return joinNamed(raw, "name")
	case typeAttachments:
		return joinNamed(raw, "filename")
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

// joinNamed reads one object or a list of objects and joins the given key of each, dropping every other key.
func joinNamed(raw json.RawMessage, key string) any {
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		var one map[string]any
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil
		}
		list = []map[string]any{one}
	}
	var names []string
	for _, o := range list {
		if s, ok := o[key].(string); ok && oneLine(s) != "" {
			names = append(names, oneLine(s))
		}
	}
	return capText(strings.Join(names, ", "), maxCellBytes)
}
