package monday

import (
	"context"
	"fmt"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	previewRows = 10
	// maxCellBytes caps one previewed cell.
	maxCellBytes = 1024

	previewColumnsQuery = `query MarmotPreviewColumns($board: [ID!]) { boards(ids: $board) { id workspace_id type columns { id title type archived } } }`
	previewItemsQuery   = `query MarmotPreviewItems($board: [ID!], $columns: [String!]) { boards(ids: $board) { items_page(limit: 10) { items { id name column_values(ids: $columns) { id text } } } } }`
	previewNamesQuery   = `query MarmotPreviewNames($board: [ID!]) { boards(ids: $board) { items_page(limit: 10) { items { id name } } } }`
)

// previewSkipped are column types the preview leaves out: personal contact details, which a preview has no need to show. The item name comes from the item itself.
var previewSkipped = map[string]bool{"email": true, "phone": true, "location": true, "name": true}

// FetchSampleData previews a board: its first ten items in the board's order, with the item name and the text monday.com shows for each column, in board order. It runs only when the config turns the preview on. Email, phone and location columns are never asked for.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	if !config.EnablePreview {
		return nil, nil, status.Error(codes.FailedPrecondition, "the item preview is off for this pipeline; turn on enable_preview to read items")
	}
	if a == nil || a.Type != boardType {
		return nil, nil, status.Error(codes.InvalidArgument, "only monday.com boards can be previewed")
	}
	boardID, _ := a.Metadata["board_id"].(string)
	if !idPattern.MatchString(boardID) {
		return nil, nil, status.Error(codes.InvalidArgument, "the asset names no monday.com board")
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-monday/preview")
	if err != nil {
		return nil, nil, err
	}

	var structure struct {
		Boards []struct {
			ID          string   `json:"id"`
			WorkspaceID string   `json:"workspace_id"`
			Type        string   `json:"type"`
			Columns     []column `json:"columns"`
		} `json:"boards"`
	}
	if err := c.query(ctx, previewColumnsQuery, map[string]any{"board": []string{boardID}}, &structure); err != nil {
		return nil, nil, fmt.Errorf("reading the columns of monday.com board %s: %w", boardID, err)
	}
	if len(structure.Boards) != 1 || structure.Boards[0].ID != boardID {
		return nil, nil, status.Errorf(codes.NotFound, "monday.com has no board %s the token can see", boardID)
	}
	bd := structure.Boards[0]
	if len(config.Workspaces) > 0 && !slices.Contains(config.Workspaces, bd.WorkspaceID) {
		return nil, nil, status.Errorf(codes.PermissionDenied, "board %s is not in a workspace this pipeline catalogs", boardID)
	}

	names := []string{"Name"}
	var ids []string
	for _, col := range bd.Columns {
		if col.Archived || previewSkipped[col.Type] || oneLine(col.Title) == "" || !columnIDPattern.MatchString(col.ID) {
			continue
		}
		names = append(names, oneLine(col.Title))
		ids = append(ids, col.ID)
	}

	var items struct {
		Boards []struct {
			ItemsPage struct {
				Items []struct {
					ID           string `json:"id"`
					Name         string `json:"name"`
					ColumnValues []struct {
						ID   string  `json:"id"`
						Text *string `json:"text"`
					} `json:"column_values"`
				} `json:"items"`
			} `json:"items_page"`
		} `json:"boards"`
	}
	// An empty column list would ask for every column, so a board with only skipped columns asks for names alone.
	q, vars := previewItemsQuery, map[string]any{"board": []string{boardID}, "columns": ids}
	if len(ids) == 0 {
		q, vars = previewNamesQuery, map[string]any{"board": []string{boardID}}
	}
	if err := c.query(ctx, q, vars, &items); err != nil {
		return nil, nil, fmt.Errorf("reading items of monday.com board %s: %w", boardID, err)
	}
	if len(items.Boards) != 1 {
		return nil, nil, status.Errorf(codes.NotFound, "monday.com has no board %s the token can see", boardID)
	}
	rows := make([][]any, 0, previewRows)
	for _, it := range items.Boards[0].ItemsPage.Items {
		if len(rows) == previewRows {
			break
		}
		row := make([]any, len(names))
		row[0] = capText(oneLine(it.Name), maxCellBytes)
		for _, v := range it.ColumnValues {
			// Only the columns asked for are kept, whatever else comes back.
			j := slices.Index(ids, v.ID)
			if j < 0 || v.Text == nil {
				continue
			}
			row[j+1] = capText(stripControl(*v.Text), maxCellBytes)
		}
		rows = append(rows, row)
	}
	return names, rows, nil
}
