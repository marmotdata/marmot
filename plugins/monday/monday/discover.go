package monday

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

const (
	// workspacePageSize and boardPageSize are how many workspaces and boards one page asks for; boards carry their columns and groups, so a smaller page keeps each query inside the complexity budget.
	workspacePageSize = 100
	boardPageSize     = 25
	// maxPages bounds a paging loop, so a list that never ends fails rather than running forever.
	maxPages = 2000
	// maxDescriptionBytes caps a description kept on an asset; a longer or multi-line one also goes to documentation whole.
	maxDescriptionBytes = 512
	// maxDocBytes caps a description kept as documentation.
	maxDocBytes = 64 << 10
	// maxColumnDescription caps a column description kept on its column.
	maxColumnDescription = 4096
	// maxLabels caps the status or dropdown labels kept on a column.
	maxLabels = 50
	// maxGroups caps the group titles kept on a board.
	maxGroups = 200
)

// Column types the plugin reads settings from, as the GraphQL API names them.
const (
	colStatus        = "status"
	colDropdown      = "dropdown"
	colBoardRelation = "board_relation"
	colMirror        = "mirror"
)

// mainWorkspaceID is what monday.com may send for the main workspace of an account it has not migrated, where others get no ID.
const mainWorkspaceID = "-1"

// Board object types: only boards are catalogued, not the boards that hold subitems or documents.
const boardObjectBoard = "board"

// The queries ask only for structure. None of them names items, column values, updates or a user's email, so discovery cannot read them.
const (
	workspaceFields = `id name kind description created_at`
	boardFields     = `id name description board_kind state type workspace_id workspace { id kind } board_folder_id item_terminology url folder { id name } owners { name } groups { id title position archived deleted } columns { id title type description archived settings }`

	workspacesQuery     = `query MarmotWorkspaces($page: Int!) { workspaces(limit: 100, page: $page, state: active) { ` + workspaceFields + ` } }`
	workspacesByIDQuery = `query MarmotWorkspacesByID($ids: [ID!], $page: Int!) { workspaces(ids: $ids, limit: 100, page: $page, state: active) { ` + workspaceFields + ` } }`
	boardsQuery         = `query MarmotBoards($page: Int!) { boards(limit: 25, page: $page, state: active, order_by: created_at) { ` + boardFields + ` } }`
	boardsInQuery       = `query MarmotBoardsIn($workspaceIds: [ID], $page: Int!) { boards(workspace_ids: $workspaceIds, limit: 25, page: $page, state: active, order_by: created_at) { ` + boardFields + ` } }`
)

type workspace struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
}

type group struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Position string `json:"position"`
	Archived bool   `json:"archived"`
	Deleted  bool   `json:"deleted"`
}

type column struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Type        string          `json:"type"`
	Description string          `json:"description"`
	Archived    bool            `json:"archived"`
	Settings    json.RawMessage `json:"settings"`
}

type board struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Description     string     `json:"description"`
	BoardKind       string     `json:"board_kind"`
	State           string     `json:"state"`
	Type            string     `json:"type"`
	WorkspaceID     string     `json:"workspace_id"`
	BoardFolderID   string     `json:"board_folder_id"`
	ItemTerminology string     `json:"item_terminology"`
	URL             string     `json:"url"`
	Workspace       *workspace `json:"workspace"`
	Folder          *named     `json:"folder"`
	Owners          []named    `json:"owners"`
	Groups          []group    `json:"groups"`
	Columns         []column   `json:"columns"`
}

type named struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (b *board) column(id string) *column {
	for i := range b.Columns {
		if b.Columns[i].ID == id {
			return &b.Columns[i]
		}
	}
	return nil
}

// flexID decodes an ID monday.com sends as a number or a string.
type flexID string

func (f *flexID) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		*f = flexID(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*f = flexID(n.String())
	return nil
}

type label struct {
	Label         string `json:"label"`
	IsDeactivated bool   `json:"is_deactivated"`
}

// columnSettings decodes the settings the plugin reads: the labels of a status or dropdown column, the boards a connect boards column links to, and the relation columns and linked columns of a mirror column.
type columnSettings struct {
	Labels         []label         `json:"labels"`
	BoardIDs       []flexID        `json:"boardIds"`
	RelationColumn map[string]bool `json:"relation_column"`
	Displayed      json.RawMessage `json:"displayed_linked_columns"`
}

// linked is one board a mirror column shows, with the columns of it shown.
type linked struct {
	BoardID   string
	ColumnIDs []string
}

func (c *column) settings() columnSettings {
	var s columnSettings
	if len(c.Settings) == 0 || string(c.Settings) == "null" {
		return s
	}
	raw := c.Settings
	// Some versions send settings as a JSON-encoded string.
	var str string
	if json.Unmarshal(raw, &str) == nil {
		raw = json.RawMessage(str)
	}
	_ = json.Unmarshal(raw, &s)
	return s
}

// displayed reads a mirror column's linked boards and columns, sent as a list of {board_id, column_ids} or, in older settings, as a map from board ID to column IDs.
func (s columnSettings) displayed() []linked {
	if len(s.Displayed) == 0 || string(s.Displayed) == "null" {
		return nil
	}
	var list []struct {
		BoardID   flexID   `json:"board_id"`
		ColumnIDs []string `json:"column_ids"`
	}
	var out []linked
	if json.Unmarshal(s.Displayed, &list) == nil {
		for _, l := range list {
			if l.BoardID != "" {
				out = append(out, linked{BoardID: string(l.BoardID), ColumnIDs: l.ColumnIDs})
			}
		}
		return out
	}
	var byBoard map[string][]string
	if json.Unmarshal(s.Displayed, &byBoard) == nil {
		for id, cols := range byBoard {
			out = append(out, linked{BoardID: id, ColumnIDs: cols})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].BoardID < out[j].BoardID })
	}
	return out
}

// boardIDs returns the boards a column names.
func boardIDs(ids []flexID) []string {
	var out []string
	for _, id := range ids {
		if s := string(id); idPattern.MatchString(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// boardIDs returns the boards a column names, without those the run leaves out.
func (b *builder) boardIDs(ids []flexID) []string {
	return slices.DeleteFunc(boardIDs(ids), func(id string) bool { return b.private[id] })
}

// openWorkspace reports whether a workspace is catalogued: one that is open to the account, or that the pipeline names.
func (c *Config) openWorkspace(w *workspace) bool {
	return w.Kind == "open" || slices.Contains(c.Workspaces, w.ID)
}

// openBoard reports whether the whole account may see a board, given its workspace's ID and what monday.com tells of the workspace, if anything. Only its subscribers see a private or a shareable board.
func (c *Config) openBoard(kind, workspaceID string, ws *workspace) bool {
	if kind != "public" || c.unknownWorkspace(workspaceID, ws) {
		return false
	}
	return ws == nil || ws.Kind == "" || c.openWorkspace(ws)
}

// unknownWorkspace reports whether monday.com does not tell who may open a board's workspace, which may be a closed one. The main workspace, which everyone is in, has no ID or mainWorkspaceID.
func (c *Config) unknownWorkspace(workspaceID string, ws *workspace) bool {
	return (ws == nil || ws.Kind == "") && workspaceID != "" && workspaceID != mainWorkspaceID && !slices.Contains(c.Workspaces, workspaceID)
}

// listWorkspaces reads every workspace in scope, page by page.
func listWorkspaces(ctx context.Context, c *client, ids []string) ([]workspace, error) {
	var all []workspace
	for page := 1; page <= maxPages; page++ {
		vars := map[string]any{"page": page}
		q := workspacesQuery
		if len(ids) > 0 {
			q, vars["ids"] = workspacesByIDQuery, ids
		}
		var out struct {
			Workspaces []*workspace `json:"workspaces"`
		}
		if err := c.query(ctx, q, vars, &out); err != nil {
			return nil, fmt.Errorf("listing monday.com workspaces: %w", err)
		}
		for _, w := range out.Workspaces {
			if w == nil {
				continue
			}
			if !idPattern.MatchString(w.ID) {
				return nil, fmt.Errorf("monday.com listed a workspace with ID %q, which is not a workspace ID", w.ID)
			}
			all = append(all, *w)
		}
		if len(out.Workspaces) < workspacePageSize {
			return all, nil
		}
	}
	return nil, fmt.Errorf("listing monday.com workspaces: more than %d pages", maxPages)
}

// listBoards reads every active board in scope with its columns and groups, page by page. It never reads an item.
func listBoards(ctx context.Context, c *client, workspaceIDs []string) ([]board, error) {
	var all []board
	seen := map[string]bool{}
	for page := 1; page <= maxPages; page++ {
		vars := map[string]any{"page": page}
		q := boardsQuery
		if len(workspaceIDs) > 0 {
			q, vars["workspaceIds"] = boardsInQuery, workspaceIDs
		}
		var out struct {
			Boards []*board `json:"boards"`
		}
		if err := c.query(ctx, q, vars, &out); err != nil {
			return nil, fmt.Errorf("listing monday.com boards: %w", err)
		}
		for _, b := range out.Boards {
			if b == nil {
				continue
			}
			if !idPattern.MatchString(b.ID) {
				return nil, fmt.Errorf("monday.com listed a board with ID %q, which is not a board ID", b.ID)
			}
			if seen[b.ID] {
				continue
			}
			seen[b.ID] = true
			if b.WorkspaceID == mainWorkspaceID {
				b.WorkspaceID = ""
			}
			all = append(all, *b)
		}
		if len(out.Boards) < boardPageSize {
			return all, nil
		}
	}
	return nil, fmt.Errorf("listing monday.com boards: more than %d pages", maxPages)
}

// Discover catalogues every workspace in scope and the structure of its boards. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-monday")
	if err != nil {
		return nil, err
	}
	workspaces, err := listWorkspaces(ctx, c, config.Workspaces)
	if err != nil {
		return nil, err
	}
	for _, id := range config.Workspaces {
		if !slices.ContainsFunc(workspaces, func(w workspace) bool { return w.ID == id }) {
			return nil, fmt.Errorf("workspace %s is not one the monday.com token can see; give its user access to it or remove it from workspaces", id)
		}
	}
	boards, err := listBoards(ctx, c, config.Workspaces)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, workspaces, boards)
	if n := len(workspaces) - len(b.workspaces); n+len(b.private) > 0 {
		log.Info().Int("workspaces", n).Int("boards", len(b.private)).Msg("Left out workspaces and boards that monday.com does not say the whole account may see")
	}
	if err := b.build(); err != nil {
		return nil, err
	}
	var left []leftOut
	unplaced := false
	for i := range boards {
		bd := &boards[i]
		unplaced = unplaced || b.unknown[bd.ID] || len(workspaces) == 0 && bd.WorkspaceID != "" && b.byID[bd.ID] != nil
		if b.private[bd.ID] && !b.unknown[bd.ID] {
			left = append(left, leftOut{b.boardMRN(bd.ID), boardType})
		}
		// Only a board tells of a closed workspace the token's user is not in.
		if ws := bd.Workspace; ws != nil && ws.Kind != "" && !config.openWorkspace(ws) {
			left = append(left, leftOut{b.workspaceMRN(ws.ID), workspaceType})
		}
	}
	for i := range workspaces {
		if !config.openWorkspace(&workspaces[i]) {
			left = append(left, leftOut{b.workspaceMRN(workspaces[i].ID), workspaceType})
		}
	}
	if unplaced {
		types := []string{workspaceType}
		if len(b.unknown) > 0 {
			types = append(types, boardType)
		}
		for _, t := range types {
			b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Type: t, Reason: "monday.com listed boards but not the workspaces that some of them are in. The token's user may have lost its access to the workspaces."})
		}
	}
	letGo(ctx, b.result, left)
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("monday.com discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config     *Config
	workspaces []workspace
	wsByID     map[string]*workspace
	boards     []board
	byID       map[string]*board
	// private holds the boards left out because only some of the account may see them.
	private map[string]bool
	// unknown holds those of them that are public in a workspace nothing is known of, so they count as unread, not as closed.
	unknown map[string]bool
	result  *pluginsdk.DiscoveryResult
	seen    map[string]bool
	// edges maps each edge's key to its index in result.Lineage.
	edges map[string]int
}

func newBuilder(config *Config, workspaces []workspace, boards []board) *builder {
	b := &builder{
		config: config, workspaces: workspaces, wsByID: map[string]*workspace{},
		result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]int{}, byID: map[string]*board{}, private: map[string]bool{}, unknown: map[string]bool{},
	}
	// A workspace that isn't open to the account is catalogued only when the pipeline names it.
	b.workspaces = slices.DeleteFunc(slices.Clone(b.workspaces), func(w workspace) bool { return !config.openWorkspace(&w) })
	for i := range b.workspaces {
		b.wsByID[b.workspaces[i].ID] = &b.workspaces[i]
	}
	listed := map[string]*workspace{}
	for i := range workspaces {
		listed[workspaces[i].ID] = &workspaces[i]
	}
	for _, bd := range boards {
		if bd.Type != "" && bd.Type != boardObjectBoard {
			continue
		}
		ws := cmp.Or(listed[bd.WorkspaceID], bd.Workspace)
		if !config.openBoard(bd.BoardKind, bd.WorkspaceID, ws) {
			b.private[bd.ID] = true
			if bd.BoardKind == "public" && config.unknownWorkspace(bd.WorkspaceID, ws) {
				b.unknown[bd.ID] = true
			}
			continue
		}
		b.boards = append(b.boards, bd)
	}
	for i := range b.boards {
		b.byID[b.boards[i].ID] = &b.boards[i]
	}
	return b
}

func (b *builder) workspaceMRN(id string) string {
	return b.config.AssetMRN(workspaceType, provider, id)
}

func (b *builder) boardMRN(id string) string {
	return b.config.AssetMRN(boardType, provider, id)
}

func (b *builder) build() error {
	for i := range b.workspaces {
		w := &b.workspaces[i]
		name := oneLine(w.Name)
		if name == "" {
			name = w.ID
		}
		md := map[string]any{"workspace_id": w.ID}
		setIf(md, "kind", w.Kind)
		setIf(md, "created_at", w.CreatedAt)
		mrn := b.workspaceMRN(w.ID)
		if b.add(workspaceType, name, mrn, describe(w.Description), "", md) {
			b.document(mrn, w.Description)
		}
	}
	for i := range b.boards {
		if err := b.board(&b.boards[i]); err != nil {
			return err
		}
	}
	b.result.Lineage = dropShadowedReferences(b.result.Lineage)
	return nil
}

func (b *builder) board(bd *board) error {
	mrn := b.boardMRN(bd.ID)
	name := oneLine(bd.Name)
	if name == "" {
		name = bd.ID
	}
	md := map[string]any{"board_id": bd.ID}
	if w, ok := b.wsByID[bd.WorkspaceID]; ok {
		setIf(md, "workspace", oneLine(w.Name))
	}
	setIf(md, "workspace_id", bd.WorkspaceID)
	setIf(md, "board_kind", bd.BoardKind)
	setIf(md, "state", bd.State)
	if bd.Folder != nil {
		setIf(md, "board_folder", oneLine(bd.Folder.Name))
	}
	setIf(md, "board_folder_id", bd.BoardFolderID)
	setIf(md, "item_terminology", oneLine(bd.ItemTerminology))
	setIf(md, "url", bd.URL)
	var owners []string
	for _, o := range bd.Owners {
		if n := oneLine(o.Name); n != "" && !slices.Contains(owners, n) {
			owners = append(owners, n)
		}
	}
	if len(owners) > 0 {
		md["owners"] = owners
	}
	if groups, truncated := groupTitles(bd.Groups); len(groups) > 0 {
		md["groups"] = groups
		if truncated {
			md["groups_truncated"] = true
		}
	}

	cols, connected, mirrored := b.columns(bd)
	if len(connected) > 0 {
		md["connected_boards"] = connected
	}
	if len(mirrored) > 0 {
		md["mirrored_boards"] = mirrored
	}
	if !b.add(boardType, name, mrn, describe(bd.Description), bd.URL, md) {
		return nil
	}
	if len(cols) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the columns of monday.com board %s: %w", bd.ID, err)
		}
	}
	b.document(mrn, bd.Description)
	if _, ok := b.wsByID[bd.WorkspaceID]; ok {
		b.edge(b.workspaceMRN(bd.WorkspaceID), mrn, containsEdge, nil)
	}

	for i := range bd.Columns {
		col := &bd.Columns[i]
		if col.Archived {
			continue
		}
		set := col.settings()
		switch col.Type {
		case colBoardRelation:
			for _, id := range b.boardIDs(set.BoardIDs) {
				if _, ok := b.byID[id]; ok {
					b.edge(mrn, b.boardMRN(id), referencesEdge, nil)
				}
			}
		case colMirror:
			for _, src := range b.mirrorSources(bd, set) {
				srcBoard, ok := b.byID[src.BoardID]
				if !ok || src.BoardID == bd.ID {
					continue
				}
				var from []string
				for _, cid := range src.ColumnIDs {
					if sc := srcBoard.column(cid); sc != nil && oneLine(sc.Title) != "" {
						from = append(from, columnName(srcBoard, sc))
					}
				}
				var colEdge *pluginsdk.ColumnEdge
				if len(from) > 0 && oneLine(col.Title) != "" {
					colEdge = &pluginsdk.ColumnEdge{FromColumns: from, ToColumn: columnName(bd, col), Transform: "mirror"}
				}
				b.edge(b.boardMRN(src.BoardID), mrn, dependsOnEdge, colEdge)
			}
		}
	}
	return nil
}

// mirrorSources returns the boards a mirror column shows, without those the run leaves out.
func (b *builder) mirrorSources(bd *board, set columnSettings) []linked {
	return slices.DeleteFunc(bd.mirrorSources(set), func(l linked) bool { return b.private[l.BoardID] })
}

// mirrorSources returns the boards a mirror column shows: the boards its settings name with the columns shown, or else every board its relation columns connect to.
func (b *board) mirrorSources(set columnSettings) []linked {
	if d := set.displayed(); len(d) > 0 {
		var out []linked
		for _, l := range d {
			if idPattern.MatchString(l.BoardID) {
				out = append(out, l)
			}
		}
		return out
	}
	var out []linked
	for _, relID := range sortedKeys(set.RelationColumn) {
		rel := b.column(relID)
		if rel == nil || rel.Type != colBoardRelation {
			continue
		}
		for _, id := range boardIDs(rel.settings().BoardIDs) {
			out = append(out, linked{BoardID: id})
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	var keys []string
	for k, v := range m {
		if v {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// groupTitles returns a board's live group titles in board order, capped.
func groupTitles(groups []group) ([]string, bool) {
	live := make([]group, 0, len(groups))
	for _, g := range groups {
		if !g.Archived && !g.Deleted && oneLine(g.Title) != "" {
			live = append(live, g)
		}
	}
	sort.SliceStable(live, func(i, j int) bool {
		pi, ei := strconv.ParseFloat(live[i].Position, 64)
		pj, ej := strconv.ParseFloat(live[j].Position, 64)
		if ei != nil || ej != nil {
			return false
		}
		return pi < pj
	})
	var out []string
	for _, g := range live {
		if len(out) == maxGroups {
			return out, true
		}
		out = append(out, oneLine(g.Title))
	}
	return out, false
}

// dropShadowedReferences removes a REFERENCES edge when a DEPENDS_ON edge joins the same two boards in the same direction. Marmot keeps one edge per source and target, so sending both would merge them; the DEPENDS_ON edge says more, since it carries the column lineage. A two-way connection with a mirror column on its other side is the usual case.
func dropShadowedReferences(edges []pluginsdk.LineageEdge) []pluginsdk.LineageEdge {
	depends := map[string]bool{}
	for _, e := range edges {
		if e.Type == dependsOnEdge {
			depends[e.Source+"\x00"+e.Target] = true
		}
	}
	out := edges[:0]
	for _, e := range edges {
		if e.Type == referencesEdge && depends[e.Source+"\x00"+e.Target] {
			continue
		}
		out = append(out, e)
	}
	return out
}

// boardColumn is a column as a schema column: the canonical column plus what monday.com says about its settings.
type boardColumn struct {
	pluginsdk.Column
	ColumnID        string   `json:"column_id"`
	Labels          []string `json:"labels,omitempty"`
	LabelsTruncated bool     `json:"labels_truncated,omitempty"`
	ConnectedBoards []string `json:"connected_boards,omitempty"`
	RelationColumns []string `json:"relation_columns,omitempty"`
}

// columnName is a column's title, with its ID added when another live column of the board has the same title, so schema column names stay unique.
func columnName(bd *board, col *column) string {
	title := oneLine(col.Title)
	for i := range bd.Columns {
		other := &bd.Columns[i]
		if other.ID != col.ID && !other.Archived && oneLine(other.Title) == title {
			return title + " (" + col.ID + ")"
		}
	}
	return title
}

// columns turns a board's live columns into schema columns, in board order, and returns the boards its connect boards and mirror columns name.
func (b *builder) columns(bd *board) ([]boardColumn, []string, []string) {
	out := make([]boardColumn, 0, len(bd.Columns))
	var connected, mirrored []string
	for i := range bd.Columns {
		c := &bd.Columns[i]
		if c.Archived || oneLine(c.Title) == "" {
			continue
		}
		col := boardColumn{
			Column: pluginsdk.Column{
				Name: columnName(bd, c), DataType: c.Type, Nullable: true,
				Description: capText(strings.TrimSpace(stripControl(c.Description)), maxColumnDescription),
			},
			ColumnID: c.ID,
		}
		set := c.settings()
		switch c.Type {
		case colStatus, colDropdown:
			for _, l := range set.Labels {
				if l.IsDeactivated {
					continue
				}
				n := oneLine(l.Label)
				if n == "" || slices.Contains(col.Labels, n) {
					continue
				}
				if len(col.Labels) == maxLabels {
					col.LabelsTruncated = true
					break
				}
				col.Labels = append(col.Labels, n)
			}
		case colBoardRelation:
			col.ConnectedBoards = b.boardIDs(set.BoardIDs)
			for _, id := range col.ConnectedBoards {
				if !slices.Contains(connected, id) {
					connected = append(connected, id)
				}
			}
		case colMirror:
			for _, relID := range sortedKeys(set.RelationColumn) {
				if rel := bd.column(relID); rel != nil && !rel.Archived && oneLine(rel.Title) != "" {
					col.RelationColumns = append(col.RelationColumns, columnName(bd, rel))
				}
			}
			for _, src := range b.mirrorSources(bd, set) {
				if !slices.Contains(col.ConnectedBoards, src.BoardID) {
					col.ConnectedBoards = append(col.ConnectedBoards, src.BoardID)
				}
				if !slices.Contains(mirrored, src.BoardID) {
					mirrored = append(mirrored, src.BoardID)
				}
			}
		}
		out = append(out, col)
	}
	return out, connected, mirrored
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "monday.com", Icon: "monday", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are known. A column edge joins the edge's column lineage, once.
func (b *builder) edge(source, target, edgeType string, col *pluginsdk.ColumnEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	i, ok := b.edges[key]
	if !ok {
		i = len(b.result.Lineage)
		b.edges[key] = i
		b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
	}
	if col == nil {
		return
	}
	e := &b.result.Lineage[i]
	if !slices.ContainsFunc(e.ColumnLineage, func(c pluginsdk.ColumnEdge) bool { return c.ToColumn == col.ToColumn }) {
		e.ColumnLineage = append(e.ColumnLineage, *col)
	}
}

// document keeps a description whole as documentation when the one-line description cannot hold it.
func (b *builder) document(mrn, text string) {
	text = strings.TrimSpace(stripControl(text))
	if text == "" || text == describe(text) {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, maxDocBytes), Source: provider,
	})
	b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
}

// describe turns a description into one line.
func describe(text string) string {
	return capText(oneLine(text), maxDescriptionBytes)
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
