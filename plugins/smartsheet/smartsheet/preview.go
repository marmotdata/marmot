package smartsheet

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
	// maxPreviewColumns caps the columns a preview asks for.
	maxPreviewColumns = 100
)

// cell decodes only what the preview and the tools use from a cell. Hyperlinks, images, links to other cells and object values are dropped as the answer is decoded.
type cell struct {
	ColumnID     id              `json:"columnId"`
	Value        json.RawMessage `json:"value"`
	DisplayValue *string         `json:"displayValue"`
	Formula      string          `json:"formula"`
}

// text renders a cell as Smartsheet shows it: its display value when there is one, else its value.
func (c *cell) text() string {
	if c.DisplayValue != nil {
		return stripControl(*c.DisplayValue)
	}
	return valueText(c.Value)
}

// valueText renders a cell value, a string, number or boolean, as text, or "" for anything else.
func valueText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var scalar any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if dec.Decode(&scalar) != nil {
		return ""
	}
	switch v := scalar.(type) {
	case string:
		return stripControl(v)
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

// FetchSampleData previews a sheet: its first ten rows, with the text of each column that holds no people. It runs only when the config turns the preview on. Contact, multi-contact, created-by and modified-by columns are never asked for, so their cells never leave Smartsheet.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	if !config.EnablePreview {
		return nil, nil, status.Error(codes.FailedPrecondition, "the row preview is off for this pipeline; turn on enable_preview to read rows")
	}
	if a == nil || a.Type != sheetType {
		return nil, nil, status.Error(codes.InvalidArgument, "only Smartsheet sheets can be previewed")
	}
	sheetID, _ := a.Metadata["sheet_id"].(string)
	if !idPattern.MatchString(sheetID) {
		return nil, nil, status.Error(codes.InvalidArgument, "the asset names no Smartsheet sheet")
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-smartsheet/preview")
	if err != nil {
		return nil, nil, err
	}
	if err := inScope(ctx, c, config, sheetID); err != nil {
		return nil, nil, err
	}
	cols, err := listColumns(ctx, c, sheetID)
	if err != nil {
		return nil, nil, err
	}
	slices.SortStableFunc(cols, func(a, b column) int { return a.Index - b.Index })
	var shown []column
	for _, col := range cols {
		if col.contact() || !col.ID.valid() || oneLine(col.Title) == "" {
			continue
		}
		if len(shown) == maxPreviewColumns {
			break
		}
		shown = append(shown, col)
	}
	if len(shown) == 0 {
		return []string{}, [][]any{}, nil
	}
	names := make([]string, len(shown))
	ids := make([]string, len(shown))
	for i, col := range shown {
		names[i] = capText(oneLine(col.Title), 255)
		ids[i] = string(col.ID)
	}
	var out struct {
		Rows []struct {
			Cells []cell `json:"cells"`
		} `json:"rows"`
	}
	q := url.Values{"columnIds": {strings.Join(ids, ",")}, "pageSize": {strconv.Itoa(previewRows)}, "page": {"1"}}
	if err := c.get(ctx, "/sheets/"+sheetID, q, &out); err != nil {
		return nil, nil, fmt.Errorf("reading rows of Smartsheet sheet %s: %w", sheetID, err)
	}
	rows := make([][]any, 0, previewRows)
	for _, r := range out.Rows {
		if len(rows) == previewRows {
			break
		}
		row := make([]any, len(shown))
		for _, cl := range r.Cells {
			// Only the columns asked for are kept, whatever else comes back.
			if j := slices.Index(ids, string(cl.ColumnID)); j >= 0 {
				if t := cl.text(); t != "" {
					row[j] = capText(t, maxCellBytes)
				}
			}
		}
		rows = append(rows, row)
	}
	return names, rows, nil
}

// inScope refuses a sheet outside the workspaces the config catalogs. With none set, every sheet the token can see is in scope.
func inScope(ctx context.Context, c *client, config *Config, sheetID string) error {
	if len(config.Workspaces) == 0 {
		return nil
	}
	var path struct {
		ID id `json:"id"`
	}
	if err := c.get(ctx, "/sheets/"+sheetID+"/path", nil, &path); err != nil {
		if statusOf(err) == 404 {
			return status.Errorf(codes.NotFound, "Smartsheet has no sheet %s the token can see", sheetID)
		}
		return fmt.Errorf("reading the path of Smartsheet sheet %s: %w", sheetID, err)
	}
	if !slices.Contains(config.Workspaces, string(path.ID)) {
		return status.Errorf(codes.PermissionDenied, "sheet %s is not in a workspace this pipeline catalogs", sheetID)
	}
	return nil
}
