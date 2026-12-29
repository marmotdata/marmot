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

	previewColumnsQuery = `query MarmotPreviewColumns($board: [ID!]) { boards(ids: $board) { id board_kind workspace_id workspace { id kind } type columns { id title type archived settings } } }`
	linkedBoardsQuery   = `query MarmotLinkedBoards($ids: [ID!]) { boards(ids: $ids, limit: 100) { id board_kind workspace_id workspace { id kind } } }`
	previewItemsQuery   = `query MarmotPreviewItems($board: [ID!], $columns: [String!]) { boards(ids: $board) { items_page(limit: 10) { items { id name column_values(ids: $columns) { id text } } } } }`
	previewNamesQuery   = `query MarmotPreviewNames($board: [ID!]) { boards(ids: $board) { items_page(limit: 10) { items { id name } } } }`
)

// previewSkipped are column types the preview leaves out: personal contact details, which a preview has no need to show. The item name comes from the item itself.
var previewSkipped = map[string]bool{"email": true, "phone": true, "location": true, "name": true}

// previewBoard is a board with the workspace it is in, as the preview reads it.
type previewBoard struct {
	board
	Workspace *workspace `json:"workspace"`
}

// mayRead reports whether discovery would catalogue a board, from what the board itself says of its workspace.
func (c *Config) mayRead(kind, workspaceID string, ws *workspace) bool {
	if ws != nil && !c.openWorkspace(ws) {
		ws = nil
	}
	return openBoard(kind, workspaceID, ws)
}

// linkedBoards returns the boards whose items a connect boards or mirror column shows.
func (b *board) linkedBoards(col *column) []string {
	if col.Type == colBoardRelation {
		return boardIDs(col.settings().BoardIDs)
	}
	var out []string
	for _, l := range b.mirrorSources(col.settings()) {
		out = append(out, l.BoardID)
	}
	return out
}

// hiddenColumns returns the connect boards and mirror columns that show items of a board discovery leaves out, or whose boards are not known.
func (c *Config) hiddenColumns(ctx context.Context, api *client, b *board) (map[string]bool, error) {
	links, ids := map[string][]string{}, []string{}
	for i := range b.Columns {
		if col := &b.Columns[i]; !col.Archived && (col.Type == colBoardRelation || col.Type == colMirror) {
			links[col.ID] = b.linkedBoards(col)
			for _, id := range links[col.ID] {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
	}
	open := map[string]bool{}
	if len(ids) > 0 {
		var out struct {
			Boards []previewBoard `json:"boards"`
		}
		if err := api.query(ctx, linkedBoardsQuery, map[string]any{"ids": ids}, &out); err != nil {
			return nil, fmt.Errorf("reading who may see the boards that monday.com board %s links to: %w", b.ID, err)
		}
		for _, l := range out.Boards {
			open[l.ID] = c.mayRead(l.BoardKind, l.WorkspaceID, l.Workspace)
		}
	}
	hidden := map[string]bool{}
	for col, boards := range links {
		hidden[col] = len(boards) == 0 || slices.ContainsFunc(boards, func(id string) bool { return !open[id] })
	}
	return hidden, nil
}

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
		Boards []previewBoard `json:"boards"`
	}
	missing := status.Errorf(codes.NotFound, "board %s: %s", boardID, ErrNotFound)
	if err := c.query(ctx, previewColumnsQuery, map[string]any{"board": []string{boardID}}, &structure); err != nil {
		return nil, nil, fmt.Errorf("reading the columns of monday.com board %s: %w", boardID, err)
	}
	if len(structure.Boards) != 1 || structure.Boards[0].ID != boardID {
		return nil, nil, missing
	}
	bd := structure.Boards[0]
	if !config.mayRead(bd.BoardKind, bd.WorkspaceID, bd.Workspace) {
		return nil, nil, missing
	}
	if len(config.Workspaces) > 0 && !slices.Contains(config.Workspaces, bd.WorkspaceID) {
		return nil, nil, status.Errorf(codes.PermissionDenied, "board %s is not in a workspace this pipeline catalogs", boardID)
	}

	hidden, err := config.hiddenColumns(ctx, c, &bd.board)
	if err != nil {
		return nil, nil, err
	}
	names := []string{"Name"}
	var ids []string
	for _, col := range bd.Columns {
		if col.Archived || hidden[col.ID] || previewSkipped[col.Type] || oneLine(col.Title) == "" || !columnIDPattern.MatchString(col.ID) {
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
		return nil, nil, missing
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
