package monday

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// updateFooterPrefix starts the line the plugin appends to every update it posts, naming the task run.
	updateFooterPrefix = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin

	toolItemQuery   = `query MarmotToolItem($ids: [ID!]) { items(ids: $ids) { id name state creator_id updated_at board { id name state board_kind workspace_id workspace { id kind } } group { id title } } }`
	toolStatusQuery = `query MarmotToolStatus($ids: [ID!], $columns: [String!]) { items(ids: $ids) { id name state updated_at board { id name state columns(ids: $columns) { id title type archived settings } } column_values(ids: $columns) { id type text ... on StatusValue { label } } } }`
	toolBoardQuery  = `query MarmotToolBoard($ids: [ID!]) { boards(ids: $ids) { id name state type groups { id title archived deleted } } }`
	toolMeQuery     = `query MarmotMe { me { id } }`

	createItemMutation   = `mutation MarmotCreateItem($board: ID!, $group: String, $name: String!) { create_item(board_id: $board, group_id: $group, item_name: $name) { id name url group { id } } }`
	archiveItemMutation  = `mutation MarmotArchiveItem($item: ID!) { archive_item(item_id: $item) { id state } }`
	changeStatusMutation = `mutation MarmotChangeStatus($board: ID!, $item: ID!, $column: String!, $value: String) { change_simple_column_value(board_id: $board, item_id: $item, column_id: $column, value: $value) { id } }`
	addUpdateMutation    = `mutation MarmotAddUpdate($item: ID!, $body: String!) { create_update(item_id: $item, body: $body) { id } }`
)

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
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-monday/tools (origin %s)", origin))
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

// Execute runs a write only if its target is still in the state its plan saw. monday.com has no conditional writes, so the check is a fresh read just before the write.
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
	switch req.Tool {
	case toolCreateItem:
		return e.createItem(ctx, req)
	case toolArchiveItem:
		return e.archiveItem(ctx, req)
	case toolChangeStatus:
		return e.changeStatus(ctx, req)
	case toolAddUpdate:
		return e.addUpdate(ctx, req)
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

type toolItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	CreatorID string `json:"creator_id"`
	UpdatedAt string `json:"updated_at"`
	Board     *struct {
		ID          string     `json:"id"`
		Name        string     `json:"name"`
		State       string     `json:"state"`
		BoardKind   string     `json:"board_kind"`
		WorkspaceID string     `json:"workspace_id"`
		Workspace   *workspace `json:"workspace"`
	} `json:"board"`
	Group *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"group"`
}

// scopedItem reads an item and refuses one the token cannot see, one on a board tools may not change and one that is not active.
func (e *engine) scopedItem(ctx context.Context, id string) (*toolItem, error) {
	var out struct {
		Items []toolItem `json:"items"`
	}
	if err := e.c.query(ctx, toolItemQuery, map[string]any{"ids": []string{id}}, &out); err != nil {
		return nil, err
	}
	if len(out.Items) != 1 || out.Items[0].ID != id || out.Items[0].Board == nil {
		return nil, fmt.Errorf("item %s: %w", id, ErrNotFound)
	}
	it := &out.Items[0]
	if !e.config.Tools.writable(it.Board.ID) {
		if !e.config.openBoard(it.Board.BoardKind, it.Board.WorkspaceID, it.Board.Workspace) {
			return nil, fmt.Errorf("item %s: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("item %s is on board %s, which is %w: allow it in tools.boards", id, it.Board.ID, ErrOutOfScope)
	}
	if it.State != "active" {
		return nil, fmt.Errorf("item %s is %s: %w", id, it.State, ErrState)
	}
	return it, nil
}

func (e *engine) createItem(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	boardID := req.StringParam("board_id")
	groupID := req.StringParam("group_id")
	if !e.config.Tools.writable(boardID) {
		return nil, fmt.Errorf("board %s is %w: allow it in tools.boards", boardID, ErrOutOfScope)
	}
	var out struct {
		Boards []struct {
			ID     string  `json:"id"`
			Name   string  `json:"name"`
			State  string  `json:"state"`
			Type   string  `json:"type"`
			Groups []group `json:"groups"`
		} `json:"boards"`
	}
	if err := e.c.query(ctx, toolBoardQuery, map[string]any{"ids": []string{boardID}}, &out); err != nil {
		return nil, err
	}
	if len(out.Boards) != 1 || out.Boards[0].ID != boardID {
		return nil, fmt.Errorf("board %s: %w", boardID, ErrNotFound)
	}
	bd := out.Boards[0]
	if bd.State != "active" {
		return nil, fmt.Errorf("board %s is %s: %w", boardID, bd.State, ErrState)
	}
	var live []string
	where := fmt.Sprintf("the top group of board %q", oneLine(bd.Name))
	for _, g := range bd.Groups {
		if g.Archived || g.Deleted {
			continue
		}
		live = append(live, g.ID)
		if g.ID == groupID {
			where = fmt.Sprintf("group %q of board %q", oneLine(g.Title), oneLine(bd.Name))
		}
	}
	if groupID != "" && !slices.Contains(live, groupID) {
		return nil, fmt.Errorf("board %s has no live group %s: %w", boardID, groupID, ErrState)
	}
	goesTo := groupID
	if goesTo == "" && len(live) > 0 {
		goesTo = live[0]
	}
	name := oneLine(req.StringParam("name"))
	if name == "" {
		return nil, fmt.Errorf("name is empty once control characters and spaces are dropped: %w", ErrState)
	}
	p := &prepared{
		target:       "board/" + boardID,
		kind:         kindBoard,
		summary:      fmt.Sprintf("Create item %q in %s", name, where),
		after:        map[string]string{"name": name, "group_id": goesTo},
		precondition: "board:" + digest(append([]string{bd.State}, live...)...),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		vars := map[string]any{"board": boardID, "group": nil, "name": name}
		if groupID != "" {
			vars["group"] = groupID
		}
		var res struct {
			CreateItem *struct {
				ID    string `json:"id"`
				Name  string `json:"name"`
				URL   string `json:"url"`
				Group *named `json:"group"`
			} `json:"create_item"`
		}
		if err := e.c.mutate(ctx, createItemMutation, vars, &res); err != nil {
			return nil, nil, err
		}
		if res.CreateItem == nil || !idPattern.MatchString(res.CreateItem.ID) {
			return nil, nil, fmt.Errorf("monday.com did not return the item it created on board %s", boardID)
		}
		undo := &pluginsdk.ToolRequest{Tool: toolArchiveItem, Params: map[string]any{"item_id": res.CreateItem.ID}}
		return map[string]string{"item_id": res.CreateItem.ID, "name": res.CreateItem.Name, "url": res.CreateItem.URL}, undo, nil
	}
	return p, nil
}

func (e *engine) archiveItem(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	it, err := e.scopedItem(ctx, req.StringParam("item_id"))
	if err != nil {
		return nil, err
	}
	var me struct {
		Me *struct {
			ID string `json:"id"`
		} `json:"me"`
	}
	if err := e.c.query(ctx, toolMeQuery, nil, &me); err != nil {
		return nil, err
	}
	if me.Me == nil || me.Me.ID == "" || me.Me.ID != it.CreatorID {
		return nil, fmt.Errorf("item %s is %w", it.ID, ErrNotOurs)
	}
	groupID := ""
	if it.Group != nil {
		groupID = it.Group.ID
	}
	p := &prepared{
		target:       "item/" + it.ID,
		kind:         kindItem,
		summary:      fmt.Sprintf("Archive item %q on board %q", oneLine(it.Name), oneLine(it.Board.Name)),
		before:       map[string]string{"state": it.State},
		after:        map[string]string{"state": "archived"},
		precondition: "item:" + digest(it.State, it.UpdatedAt),
		warnings:     []string{"Undoing creates a new item with the same name; the archived item stays restorable from the board's archive in monday.com."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res struct {
			ArchiveItem *struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"archive_item"`
		}
		if err := e.c.mutate(ctx, archiveItemMutation, map[string]any{"item": it.ID}, &res); err != nil {
			return nil, nil, err
		}
		state := "archived"
		if res.ArchiveItem != nil && res.ArchiveItem.State != "" {
			state = res.ArchiveItem.State
		}
		params := map[string]any{"board_id": it.Board.ID, "name": capText(oneLine(it.Name), maxItemName)}
		if columnIDPattern.MatchString(groupID) {
			params["group_id"] = groupID
		}
		return map[string]string{"state": state}, &pluginsdk.ToolRequest{Tool: toolCreateItem, Params: params}, nil
	}
	return p, nil
}

func (e *engine) changeStatus(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	itemID := req.StringParam("item_id")
	columnID := req.StringParam("column_id")
	want := oneLine(req.StringParam("label"))
	// The scope check reads the item first, so nothing about a board outside the scope is read further.
	it, err := e.scopedItem(ctx, itemID)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []struct {
			ID        string `json:"id"`
			UpdatedAt string `json:"updated_at"`
			Board     *struct {
				ID      string   `json:"id"`
				Columns []column `json:"columns"`
			} `json:"board"`
			ColumnValues []struct {
				ID    string  `json:"id"`
				Type  string  `json:"type"`
				Text  *string `json:"text"`
				Label *string `json:"label"`
			} `json:"column_values"`
		} `json:"items"`
	}
	if err := e.c.query(ctx, toolStatusQuery, map[string]any{"ids": []string{itemID}, "columns": []string{columnID}}, &out); err != nil {
		return nil, err
	}
	if len(out.Items) != 1 || out.Items[0].Board == nil || out.Items[0].Board.ID != it.Board.ID {
		return nil, fmt.Errorf("item %s: %w", itemID, ErrNotFound)
	}
	cur := out.Items[0]
	i := slices.IndexFunc(cur.Board.Columns, func(c column) bool { return c.ID == columnID })
	if i < 0 || cur.Board.Columns[i].Archived {
		return nil, fmt.Errorf("board %s has no column %s: %w", it.Board.ID, columnID, ErrNotFound)
	}
	col := cur.Board.Columns[i]
	if col.Type != colStatus {
		return nil, fmt.Errorf("column %s of board %s is a %s column, not a status column: %w", columnID, it.Board.ID, col.Type, ErrState)
	}
	var labels []string
	for _, l := range col.settings().Labels {
		if !l.IsDeactivated && oneLine(l.Label) != "" {
			labels = append(labels, oneLine(l.Label))
		}
	}
	if want != "" && !slices.Contains(labels, want) {
		return nil, fmt.Errorf("column %q has no label %q; the tool never adds labels: %w", oneLine(col.Title), want, ErrState)
	}
	previous := ""
	for _, v := range cur.ColumnValues {
		if v.ID != columnID {
			continue
		}
		switch {
		case v.Label != nil:
			previous = oneLine(*v.Label)
		case v.Text != nil:
			previous = oneLine(*v.Text)
		}
	}
	if previous == want {
		return nil, fmt.Errorf("item %s already has status %q: %w", itemID, want, ErrState)
	}
	p := &prepared{
		target:       "item/" + itemID,
		kind:         kindItem,
		summary:      fmt.Sprintf("Change %q of item %q on board %q from %q to %q", oneLine(col.Title), oneLine(it.Name), oneLine(it.Board.Name), previous, want),
		before:       map[string]string{"label": previous},
		after:        map[string]string{"label": want},
		precondition: "status:" + digest(previous, cur.UpdatedAt),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		vars := map[string]any{"board": it.Board.ID, "item": itemID, "column": columnID, "value": nil}
		if want != "" {
			vars["value"] = want
		}
		if err := e.c.mutate(ctx, changeStatusMutation, vars, nil); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolChangeStatus, Params: map[string]any{"item_id": itemID, "column_id": columnID, "label": capText(previous, maxLabelLength)}}
		return map[string]string{"label": want}, undo, nil
	}
	return p, nil
}

// updateBody turns plain text into the HTML monday.com stores an update as, so the text shows as written and cannot carry markup.
func updateBody(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>")
}

func (e *engine) addUpdate(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	it, err := e.scopedItem(ctx, req.StringParam("item_id"))
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(req.StringParam("body")) + updateFooterPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
	p := &prepared{
		target:       "item/" + it.ID,
		kind:         kindItem,
		summary:      fmt.Sprintf("Post an update on item %q on board %q", oneLine(it.Name), oneLine(it.Board.Name)),
		after:        map[string]string{"update": text},
		precondition: "item:" + digest(it.State),
		warnings:     []string{"monday.com notifies the item's subscribers of the update."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var res struct {
			CreateUpdate *struct {
				ID string `json:"id"`
			} `json:"create_update"`
		}
		if err := e.c.mutate(ctx, addUpdateMutation, map[string]any{"item": it.ID, "body": updateBody(text)}, &res); err != nil {
			return nil, nil, err
		}
		id := ""
		if res.CreateUpdate != nil {
			id = res.CreateUpdate.ID
		}
		return map[string]string{"update_id": id, "update": text}, nil, nil
	}
	return p, nil
}
