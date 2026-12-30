package trello

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. A private board is left out before. A workspace is open to its members alone, however few they are, so only what more than the workspace may see gets it, or every text when the pipeline says include_limited.
	openStatistic = "marmot.text.open"
	// closedReason is the metadata field that says why a text isn't marked.
	closedReason = "text_closed_reason"
	closedText   = "Only the members of the workspace may see it in Trello. Open it to more people there, or use an account that sees only what everyone may and turn on include_limited."
)

const (
	// maxDescriptionBytes caps a description kept on an asset; a longer or multi-line one also goes to documentation whole.
	maxDescriptionBytes = 512
	// maxDocBytes caps a description kept as documentation.
	maxDocBytes = 64 << 10
	// maxLists caps the list names kept on a board.
	maxLists = 200
	// maxLabels caps the label names kept on a board.
	maxLabels = 50
	// maxOptions caps the options kept on a dropdown custom field.
	maxOptions = 50
	// maxMembers caps the member names kept on a board.
	maxMembers = 100
	// maxLabelsAsked is how many labels one request asks for, Trello's largest page.
	maxLabelsAsked = "1000"
)

// The field lists ask only for structure. None names a card, a comment, a checklist, an attachment or an email address, so discovery cannot read them.
const (
	workspaceFields = "id,name,displayName,desc,url,prefs"
	boardFields     = "id,name,desc,closed,idOrganization,url,prefs"
	listFields      = "id,name,pos,closed"
	labelFields     = "id,name,color"
	memberFields    = "fullName"
)

type workspace struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Desc        string `json:"desc"`
	URL         string `json:"url"`
	Prefs       *prefs `json:"prefs"`
}

// prefs holds who may see a workspace or a board.
type prefs struct {
	PermissionLevel string `json:"permissionLevel"`
}

// everybody reports whether Trello opens a workspace or board to more than the members of the workspace: to the whole enterprise or to anyone.
func (p *prefs) everybody() bool {
	return p != nil && slices.Contains([]string{"enterprise", "public"}, p.PermissionLevel)
}

type board struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Desc           string `json:"desc"`
	Closed         bool   `json:"closed"`
	IDOrganization string `json:"idOrganization"`
	URL            string `json:"url"`
	Prefs          *prefs `json:"prefs"`

	lists        []list
	labels       []label
	customFields []customField
	members      []string
}

// shared reports whether everyone in the board's workspace may see it. Trello's documents disagree on what a private board is called, so it names the levels that are wider.
func (b *board) shared() bool {
	return b.Prefs != nil && slices.Contains([]string{"org", "enterprise", "public"}, b.Prefs.PermissionLevel)
}

type list struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Pos    flexPos `json:"pos"`
	Closed bool    `json:"closed"`
}

type label struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

type member struct {
	FullName string `json:"fullName"`
}

// flexPos decodes a position Trello sends as a number, or as a string such as "98304,".
type flexPos float64

func (p *flexPos) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		f, _ := strconv.ParseFloat(strings.Trim(strings.TrimSpace(s), ","), 64)
		*p = flexPos(f)
		return nil
	}
	var f float64
	if string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	*p = flexPos(f)
	return nil
}

type fieldOption struct {
	ID    string `json:"id"`
	Value struct {
		Text string `json:"text"`
	} `json:"value"`
	Pos flexPos `json:"pos"`
}

// customField is a board's custom field. Trello's API sends name, pos and options at the top level; Atlassian's published OpenAPI document places them under display, so both are read.
type customField struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Type    string        `json:"type"`
	Pos     flexPos       `json:"pos"`
	Options []fieldOption `json:"options"`
	Display struct {
		CardFront bool          `json:"cardFront"`
		Name      string        `json:"name"`
		Pos       flexPos       `json:"pos"`
		Options   []fieldOption `json:"options"`
	} `json:"display"`
}

func (f *customField) name() string {
	if n := oneLine(f.Name); n != "" {
		return n
	}
	return oneLine(f.Display.Name)
}

func (f *customField) pos() float64 {
	if f.Pos != 0 {
		return float64(f.Pos)
	}
	return float64(f.Display.Pos)
}

func (f *customField) options() []fieldOption {
	opts := f.Options
	if len(opts) == 0 {
		opts = f.Display.Options
	}
	out := slices.Clone(opts)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Pos < out[j].Pos })
	return out
}

// listWorkspaces reads the workspaces in scope: the configured ones, or every workspace the token's user belongs to.
func listWorkspaces(ctx context.Context, c *client, configured []string) ([]workspace, error) {
	q := url.Values{"fields": {workspaceFields}}
	if len(configured) == 0 {
		var all []workspace
		if err := c.get(ctx, "/members/me/organizations", q, &all); err != nil {
			return nil, fmt.Errorf("listing Trello workspaces: %w", err)
		}
		for _, w := range all {
			if !idPattern.MatchString(w.ID) {
				return nil, fmt.Errorf("trello listed a workspace with ID %q, which is not a workspace ID", w.ID)
			}
		}
		return all, nil
	}
	var out []workspace
	seen := map[string]bool{}
	for _, idOrName := range configured {
		var w workspace
		if err := c.get(ctx, "/organizations/"+pathID(idOrName), q, &w); err != nil {
			if s := statusOf(err); s == http.StatusNotFound || s == http.StatusUnauthorized {
				return nil, fmt.Errorf("workspace %s is not one the Trello token can see; give its user access to it or remove it from workspaces: %w", idOrName, err)
			}
			return nil, fmt.Errorf("reading Trello workspace %s: %w", idOrName, err)
		}
		if !idPattern.MatchString(w.ID) {
			return nil, fmt.Errorf("trello answered workspace %s with ID %q, which is not a workspace ID", idOrName, w.ID)
		}
		if !seen[w.ID] {
			seen[w.ID] = true
			out = append(out, w)
		}
	}
	return out, nil
}

// listBoards reads the boards of one workspace, open ones only unless closed ones are asked for.
func listBoards(ctx context.Context, c *client, workspaceID string, includeClosed bool) ([]board, error) {
	filter := "open"
	if includeClosed {
		filter = "all"
	}
	var all []board
	if err := c.get(ctx, "/organizations/"+pathID(workspaceID)+"/boards", url.Values{"filter": {filter}, "fields": {boardFields}}, &all); err != nil {
		return nil, fmt.Errorf("listing the boards of Trello workspace %s: %w", workspaceID, err)
	}
	out := all[:0]
	for _, b := range all {
		if !idPattern.MatchString(b.ID) {
			return nil, fmt.Errorf("trello listed a board with ID %q, which is not a board ID", b.ID)
		}
		if b.Closed && !includeClosed {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

// readStructure reads a board's lists, labels and custom fields, and its members' display names when asked. It never reads a card.
func readStructure(ctx context.Context, c *client, b *board, members bool) error {
	base := "/boards/" + pathID(b.ID)
	if err := c.get(ctx, base+"/lists", url.Values{"filter": {"open"}, "fields": {listFields}}, &b.lists); err != nil {
		return fmt.Errorf("reading the lists of Trello board %s: %w", b.ID, err)
	}
	if err := c.get(ctx, base+"/labels", url.Values{"fields": {labelFields}, "limit": {maxLabelsAsked}}, &b.labels); err != nil {
		return fmt.Errorf("reading the labels of Trello board %s: %w", b.ID, err)
	}
	if err := c.get(ctx, base+"/customFields", nil, &b.customFields); err != nil {
		return fmt.Errorf("reading the custom fields of Trello board %s: %w", b.ID, err)
	}
	if members {
		// Only fullName is decoded, so an email address or username in the answer goes no further.
		var ms []member
		if err := c.get(ctx, base+"/members", url.Values{"fields": {memberFields}}, &ms); err != nil {
			return fmt.Errorf("reading the members of Trello board %s: %w", b.ID, err)
		}
		for _, m := range ms {
			if n := oneLine(m.FullName); n != "" && !slices.Contains(b.members, n) {
				b.members = append(b.members, n)
			}
		}
	}
	return nil
}

// Discover catalogues every workspace in scope and the structure of its boards. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-trello")
	if err != nil {
		return nil, err
	}
	workspaces, err := listWorkspaces(ctx, c, config.Workspaces)
	if err != nil {
		return nil, err
	}
	var boards []board
	var private []leftOut
	seen := map[string]bool{}
	for _, w := range workspaces {
		bs, err := listBoards(ctx, c, w.ID, config.IncludeClosed)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if seen[b.ID] {
				continue
			}
			seen[b.ID] = true
			if !b.shared() {
				private = append(private, leftOut{config.AssetMRN(boardType, provider, b.ID), boardType})
				continue
			}
			if b.IDOrganization == "" {
				b.IDOrganization = w.ID
			}
			if err := readStructure(ctx, c, &b, config.IncludeMembers); err != nil {
				return nil, err
			}
			boards = append(boards, b)
		}
	}
	if len(private) > 0 {
		log.Info().Int("boards", len(private)).Msg("Left out boards that Trello does not say their whole workspace may see")
	}
	b := newBuilder(config, workspaces)
	for i := range boards {
		if err := b.board(&boards[i]); err != nil {
			return nil, err
		}
	}
	letGo(ctx, b.result, private)
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Trello discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	wsByID map[string]*workspace
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
}

func newBuilder(config *Config, workspaces []workspace) *builder {
	b := &builder{config: config, wsByID: map[string]*workspace{}, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}}
	for i := range workspaces {
		w := &workspaces[i]
		b.wsByID[w.ID] = w
		name := oneLine(w.DisplayName)
		if name == "" {
			name = oneLine(w.Name)
		}
		if name == "" {
			name = w.ID
		}
		md := map[string]any{"workspace_id": w.ID}
		setIf(md, "workspace_name", oneLine(w.Name))
		setIf(md, "url", w.URL)
		mrn := b.workspaceMRN(w.ID)
		open := config.IncludeLimited || w.Prefs.everybody()
		if b.add(workspaceType, name, mrn, describe(w.Desc, open), w.URL, md) {
			b.document(mrn, w.Desc, md, open)
		}
	}
	return b
}

func (b *builder) workspaceMRN(id string) string {
	return b.config.AssetMRN(workspaceType, provider, id)
}

func (b *builder) boardMRN(id string) string {
	return b.config.AssetMRN(boardType, provider, id)
}

func (b *builder) board(bd *board) error {
	mrn := b.boardMRN(bd.ID)
	name := oneLine(bd.Name)
	if name == "" {
		name = bd.ID
	}
	md := map[string]any{"board_id": bd.ID, "closed": bd.Closed}
	w, inWorkspace := b.wsByID[bd.IDOrganization]
	if inWorkspace {
		name := oneLine(w.DisplayName)
		if name == "" {
			name = oneLine(w.Name)
		}
		setIf(md, "workspace", name)
	}
	setIf(md, "workspace_id", bd.IDOrganization)
	if bd.Prefs != nil {
		setIf(md, "permission_level", oneLine(bd.Prefs.PermissionLevel))
	}
	setIf(md, "url", bd.URL)
	if names, truncated := listNames(bd.lists); len(names) > 0 {
		md["lists"] = names
		if truncated {
			md["lists_truncated"] = true
		}
	}
	if names, truncated := labelNames(bd.labels); len(names) > 0 {
		md["labels"] = names
		if truncated {
			md["labels_truncated"] = true
		}
	}
	if len(bd.members) > 0 {
		ms := bd.members
		if len(ms) > maxMembers {
			ms = ms[:maxMembers]
			md["members_truncated"] = true
		}
		md["members"] = ms
	}
	open := b.config.IncludeLimited || bd.Prefs.everybody()
	if !b.add(boardType, name, mrn, describe(bd.Desc, open), bd.URL, md) {
		return nil
	}
	if cols := columns(bd.customFields); len(cols) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the custom fields of Trello board %s: %w", bd.ID, err)
		}
	}
	b.document(mrn, bd.Desc, md, open)
	if inWorkspace {
		b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: b.workspaceMRN(bd.IDOrganization), Target: mrn, Type: containsEdge})
	}
	return nil
}

// listNames returns a board's open list names in board order, capped.
func listNames(lists []list) ([]string, bool) {
	open := make([]list, 0, len(lists))
	for _, l := range lists {
		if !l.Closed && oneLine(l.Name) != "" {
			open = append(open, l)
		}
	}
	sort.SliceStable(open, func(i, j int) bool { return open[i].Pos < open[j].Pos })
	var out []string
	for _, l := range open {
		if len(out) == maxLists {
			return out, true
		}
		out = append(out, oneLine(l.Name))
	}
	return out, false
}

// labelNames returns a board's named labels, sorted and capped. A label with a colour and no name says nothing to keep.
func labelNames(labels []label) ([]string, bool) {
	var names []string
	for _, l := range labels {
		if n := oneLine(l.Name); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if len(names) > maxLabels {
		return names[:maxLabels], true
	}
	return names, false
}

// fieldColumn is a custom field as a schema column: the canonical column plus what Trello says about the field.
type fieldColumn struct {
	pluginsdk.Column
	FieldID          string   `json:"field_id"`
	Options          []string `json:"options,omitempty"`
	OptionsTruncated bool     `json:"options_truncated,omitempty"`
	ShowOnCardFront  bool     `json:"show_on_card_front,omitempty"`
}

// columns turns a board's custom fields into schema columns, in board order.
func columns(fields []customField) []fieldColumn {
	sorted := slices.Clone(fields)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].pos() < sorted[j].pos() })
	out := make([]fieldColumn, 0, len(sorted))
	used := map[string]bool{}
	for i := range sorted {
		f := &sorted[i]
		name := f.name()
		if name == "" || !idPattern.MatchString(f.ID) {
			continue
		}
		if used[name] {
			name += " (" + f.ID + ")"
		}
		used[name] = true
		col := fieldColumn{
			Column:          pluginsdk.Column{Name: name, DataType: oneLine(f.Type), Nullable: true},
			FieldID:         f.ID,
			ShowOnCardFront: f.Display.CardFront,
		}
		if f.Type == "list" {
			for _, o := range f.options() {
				t := oneLine(o.Value.Text)
				if t == "" || slices.Contains(col.Options, t) {
					continue
				}
				if len(col.Options) == maxOptions {
					col.OptionsTruncated = true
					break
				}
				col.Options = append(col.Options, t)
			}
		}
		out = append(out, col)
	}
	return out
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Trello", Icon: "trello", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// document keeps a description whole as documentation when the one-line description cannot hold it, or may not.
func (b *builder) document(mrn, text string, metadata map[string]any, open bool) {
	text = strings.TrimSpace(stripControl(text))
	if text == "" || text == describe(text, open) {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, maxDocBytes), Source: provider,
	})
	if !open {
		metadata[closedReason] = closedText
		return
	}
	b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
}

// describe turns a description into one line. Search and models read the descriptions of assets, so one that isn't open to everybody goes to documentation alone.
func describe(text string, open bool) string {
	if !open {
		return ""
	}
	return capText(oneLine(text), maxDescriptionBytes)
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
