package clickup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxDescriptionBytes caps a description kept on an asset; a longer or multi-line one also goes to documentation whole.
	maxDescriptionBytes = 512
	// maxDocBytes caps a list description kept as documentation.
	maxDocBytes = 128 << 10
	// maxOptions caps the options kept on a drop-down or labels field.
	maxOptions = 50
	// maxFields caps the custom fields kept as a list's columns.
	maxFields = 200
	// maxMembers caps the member names kept on a workspace or space.
	maxMembers = 200
	// appURL is where ClickUp's web app lives, for links to workspaces and lists.
	appURL = "https://app.clickup.com"
)

// Custom field types the plugin reads settings from, as the API names them.
const (
	fieldDropDown         = "drop_down"
	fieldLabels           = "labels"
	fieldListRelationship = "list_relationship"
)

// The structs below decode only the structure discovery keeps. Email addresses, profile pictures, task counts and every other field ClickUp sends are dropped as the answer is decoded, so they never reach an asset.

type member struct {
	User struct {
		Username string `json:"username"`
	} `json:"user"`
}

type team struct {
	ID      flexString `json:"id"`
	Name    string     `json:"name"`
	Members []member   `json:"members"`
}

type taskStatus struct {
	Status     string     `json:"status"`
	Type       string     `json:"type"`
	Orderindex flexString `json:"orderindex"`
}

type space struct {
	ID                flexString                 `json:"id"`
	Name              string                     `json:"name"`
	Private           bool                       `json:"private"`
	Archived          bool                       `json:"archived"`
	Statuses          []taskStatus               `json:"statuses"`
	MultipleAssignees bool                       `json:"multiple_assignees"`
	Features          map[string]json.RawMessage `json:"features"`
	Members           []member                   `json:"members"`
	team              *team
}

type folder struct {
	ID               flexString   `json:"id"`
	Name             string       `json:"name"`
	Hidden           bool         `json:"hidden"`
	Archived         bool         `json:"archived"`
	OverrideStatuses bool         `json:"override_statuses"`
	Statuses         []taskStatus `json:"statuses"`
	ParentFolder     flexString   `json:"parent_folder"`
	space            *space
	// untold says that ClickUp does not tell whether the folder is private.
	untold bool
}

type list struct {
	ID               flexString      `json:"id"`
	Name             string          `json:"name"`
	Content          string          `json:"content"`
	Archived         bool            `json:"archived"`
	OverrideStatuses bool            `json:"override_statuses"`
	Statuses         []taskStatus    `json:"statuses"`
	Priority         json.RawMessage `json:"priority"`
	DueDate          flexString      `json:"due_date"`
	space            *space
	folder           *folder
	fields           []field
	// closed says that ClickUp does not say that everybody may see the list.
	closed bool
}

type option struct {
	ID         flexString `json:"id"`
	Name       string     `json:"name"`
	Label      string     `json:"label"`
	Orderindex flexString `json:"orderindex"`
}

func (o option) title() string {
	if n := oneLine(o.Name); n != "" {
		return n
	}
	return oneLine(o.Label)
}

type field struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	TypeConfig struct {
		Options       []option   `json:"options"`
		SubcategoryID flexString `json:"subcategory_id"`
	} `json:"type_config"`
	HideFromGuests bool `json:"hide_from_guests"`
}

// linkedList is the list a relationship field links to, which ClickUp names a subcategory, or "".
func (f *field) linkedList() string {
	if f.Type != fieldListRelationship {
		return ""
	}
	if id := string(f.TypeConfig.SubcategoryID); idPattern.MatchString(id) {
		return id
	}
	return ""
}

// archivedValues are the archived query values a listing is read with: live objects, and archived ones too when the config asks.
func archivedValues(config *Config) []string {
	if config.IncludeArchived {
		return []string{"false", "true"}
	}
	return []string{"false"}
}

func listTeams(ctx context.Context, c *client) ([]team, error) {
	var out struct {
		Teams []team `json:"teams"`
	}
	if err := c.get(ctx, "/team", nil, &out); err != nil {
		return nil, fmt.Errorf("listing ClickUp workspaces: %w", err)
	}
	for _, t := range out.Teams {
		if !idPattern.MatchString(string(t.ID)) {
			return nil, fmt.Errorf("ClickUp listed a workspace with ID %q, which is not a workspace ID", t.ID)
		}
	}
	return out.Teams, nil
}

func listSpaces(ctx context.Context, c *client, config *Config, t *team) ([]space, error) {
	var all []space
	seen := map[flexString]bool{}
	for _, archived := range archivedValues(config) {
		var out struct {
			Spaces []space `json:"spaces"`
		}
		if err := c.get(ctx, "/team/"+string(t.ID)+"/space", url.Values{"archived": {archived}}, &out); err != nil {
			return nil, fmt.Errorf("listing the spaces of ClickUp workspace %s: %w", t.ID, err)
		}
		for _, s := range out.Spaces {
			if !idPattern.MatchString(string(s.ID)) {
				return nil, fmt.Errorf("ClickUp listed a space with ID %q, which is not a space ID", s.ID)
			}
			if seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			s.Archived = s.Archived || archived == "true"
			s.team = t
			all = append(all, s)
		}
	}
	return all, nil
}

func listFolders(ctx context.Context, c *client, config *Config, s *space) ([]folder, error) {
	var all []folder
	seen := map[flexString]bool{}
	for _, archived := range archivedValues(config) {
		var out struct {
			Folders []folder `json:"folders"`
		}
		if err := c.get(ctx, "/space/"+string(s.ID)+"/folder", url.Values{"archived": {archived}}, &out); err != nil {
			return nil, fmt.Errorf("listing the folders of ClickUp space %s: %w", s.ID, err)
		}
		for _, f := range out.Folders {
			if !idPattern.MatchString(string(f.ID)) {
				return nil, fmt.Errorf("ClickUp listed a folder with ID %q, which is not a folder ID", f.ID)
			}
			if seen[f.ID] {
				continue
			}
			seen[f.ID] = true
			f.Archived = f.Archived || archived == "true"
			f.space = s
			all = append(all, f)
		}
	}
	return all, nil
}

// listLists reads the lists of a folder, or the folderless lists of a space when f is nil.
func listLists(ctx context.Context, c *client, config *Config, s *space, f *folder) ([]list, error) {
	path, where := "/space/"+string(s.ID)+"/list", "space "+string(s.ID)
	if f != nil {
		path, where = "/folder/"+string(f.ID)+"/list", "folder "+string(f.ID)
	}
	var all []list
	seen := map[flexString]bool{}
	for _, archived := range archivedValues(config) {
		var out struct {
			Lists []list `json:"lists"`
		}
		if err := c.get(ctx, path, url.Values{"archived": {archived}}, &out); err != nil {
			return nil, fmt.Errorf("listing the lists of ClickUp %s: %w", where, err)
		}
		for _, l := range out.Lists {
			if !idPattern.MatchString(string(l.ID)) {
				return nil, fmt.Errorf("ClickUp listed a list with ID %q, which is not a list ID", l.ID)
			}
			if seen[l.ID] {
				continue
			}
			seen[l.ID] = true
			l.Archived = l.Archived || archived == "true"
			l.space, l.folder = s, f
			all = append(all, l)
		}
	}
	return all, nil
}

func listFields(ctx context.Context, c *client, listID string) ([]field, error) {
	var out struct {
		Fields []field `json:"fields"`
	}
	if err := c.get(ctx, "/list/"+listID+"/field", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the custom fields of ClickUp list %s: %w", listID, err)
	}
	return out.Fields, nil
}

// Discover catalogues every workspace in scope and the structure below it. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal. No call it makes reads a task.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-clickup")
	if err != nil {
		return nil, err
	}
	teams, err := listTeams(ctx, c)
	if err != nil {
		return nil, err
	}
	if len(config.Workspaces) > 0 {
		teams = slices.DeleteFunc(teams, func(t team) bool { return !slices.Contains(config.Workspaces, string(t.ID)) })
		for _, id := range config.Workspaces {
			if !slices.ContainsFunc(teams, func(t team) bool { return string(t.ID) == id }) {
				return nil, fmt.Errorf("workspace %s is not one the ClickUp token can reach; authorize it for the token or remove it from workspaces", id)
			}
		}
	}

	var spaces []space
	for i := range teams {
		got, err := listSpaces(ctx, c, config, &teams[i])
		if err != nil {
			return nil, err
		}
		spaces = append(spaces, got...)
	}
	if len(config.Spaces) > 0 {
		spaces = slices.DeleteFunc(spaces, func(sp space) bool { return !slices.Contains(config.Spaces, string(sp.ID)) })
		for _, id := range config.Spaces {
			if !slices.ContainsFunc(spaces, func(sp space) bool { return string(sp.ID) == id }) {
				return nil, fmt.Errorf("space %s is not in a workspace this pipeline catalogs, or the token cannot see it", id)
			}
		}
	}

	var left leftOut
	spaces = left.leaveOutSpaces(config, spaces)

	// Pointers into folders and lists are taken once each slice is complete.
	var folders []folder
	for i := range spaces {
		got, err := listFolders(ctx, c, config, &spaces[i])
		if err != nil {
			return nil, err
		}
		folders = append(folders, got...)
	}
	if folders, err = left.leaveOutFolders(ctx, c, config, folders); err != nil {
		return nil, err
	}
	var lists []list
	for i := range spaces {
		got, err := listLists(ctx, c, config, &spaces[i], nil)
		if err != nil {
			return nil, err
		}
		lists = append(lists, got...)
	}
	for i := range folders {
		got, err := listLists(ctx, c, config, folders[i].space, &folders[i])
		if err != nil {
			return nil, err
		}
		lists = append(lists, got...)
	}
	if lists, err = left.leaveOutLists(ctx, c, config, lists); err != nil {
		return nil, err
	}
	if config.IncludeCustomFields {
		for i := range lists {
			if lists[i].fields, err = listFields(ctx, c, string(lists[i].ID)); err != nil {
				return nil, err
			}
		}
	}

	b := newBuilder(config, teams, spaces, folders, lists)
	if err := b.build(); err != nil {
		return nil, err
	}
	left.sayWhoMaySee(b)
	left.letGo(ctx, b)
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("ClickUp discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config  *Config
	teams   []team
	spaces  []space
	folders []folder
	lists   []list
	// folderIDs and listIDs are the folders and lists this run catalogues.
	folderIDs map[string]bool
	listIDs   map[string]bool
	result    *pluginsdk.DiscoveryResult
	seen      map[string]bool
	edges     map[string]bool
}

func newBuilder(config *Config, teams []team, spaces []space, folders []folder, lists []list) *builder {
	b := &builder{
		config: config, teams: teams, spaces: spaces, folders: folders, lists: lists,
		folderIDs: map[string]bool{}, listIDs: map[string]bool{},
		result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{},
	}
	for _, f := range folders {
		b.folderIDs[string(f.ID)] = true
	}
	for _, l := range lists {
		b.listIDs[string(l.ID)] = true
	}
	return b
}

func (b *builder) mrn(assetType, id string) string {
	return b.config.AssetMRN(assetType, provider, id)
}

func (b *builder) build() error {
	for i := range b.teams {
		b.workspace(&b.teams[i])
	}
	for i := range b.spaces {
		b.space(&b.spaces[i])
	}
	for i := range b.folders {
		b.folder(&b.folders[i])
	}
	for i := range b.lists {
		if err := b.list(&b.lists[i]); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) workspace(t *team) {
	id := string(t.ID)
	md := map[string]any{"workspace_id": id, "url": appURL + "/" + id}
	b.members(md, t.Members)
	b.add(workspaceType, named(t.Name, id), b.mrn(workspaceType, id), "", appURL+"/"+id, md)
}

func (b *builder) space(s *space) {
	id := string(s.ID)
	md := map[string]any{
		"space_id": id, "workspace": oneLine(s.team.Name), "workspace_id": string(s.team.ID),
		"private": s.Private, "archived": s.Archived, "multiple_assignees": s.MultipleAssignees,
	}
	if md["workspace"] == "" {
		delete(md, "workspace")
	}
	if names := statusNames(s.Statuses); len(names) > 0 {
		md["statuses"] = names
	}
	if f := enabledFeatures(s.Features); len(f) > 0 {
		md["features"] = f
	}
	b.members(md, s.Members)
	mrn := b.mrn(spaceType, id)
	if b.add(spaceType, named(s.Name, id), mrn, "", "", md) {
		b.edge(b.mrn(workspaceType, string(s.team.ID)), mrn, containsEdge)
	}
}

// folderStatuses are the statuses that apply in a folder: its own when it overrides the space's, else the space's.
func folderStatuses(f *folder) []taskStatus {
	if f.OverrideStatuses && len(f.Statuses) > 0 {
		return f.Statuses
	}
	return f.space.Statuses
}

func (b *builder) folder(f *folder) {
	id := string(f.ID)
	md := map[string]any{
		"folder_id": id, "space": oneLine(f.space.Name), "space_id": string(f.space.ID),
		"hidden": f.Hidden, "archived": f.Archived, "override_statuses": f.OverrideStatuses,
	}
	if md["space"] == "" {
		delete(md, "space")
	}
	parent := string(f.ParentFolder)
	if idPattern.MatchString(parent) && parent != id {
		md["parent_folder_id"] = parent
	}
	if names := statusNames(folderStatuses(f)); len(names) > 0 {
		md["statuses"] = names
	}
	mrn := b.mrn(folderType, id)
	if !b.add(folderType, named(f.Name, id), mrn, "", "", md) {
		return
	}
	// A nested folder sits in its parent when that parent is catalogued, else in its space.
	if b.folderIDs[parent] && parent != id {
		b.edge(b.mrn(folderType, parent), mrn, containsEdge)
	} else {
		b.edge(b.mrn(spaceType, string(f.space.ID)), mrn, containsEdge)
	}
}

// listStatuses are the statuses that apply in a list: its own when it overrides, else its folder's, else its space's.
func listStatuses(l *list) []taskStatus {
	if l.OverrideStatuses && len(l.Statuses) > 0 {
		return l.Statuses
	}
	if l.folder != nil {
		return folderStatuses(l.folder)
	}
	return l.space.Statuses
}

func (b *builder) list(l *list) error {
	id := string(l.ID)
	teamID := string(l.space.team.ID)
	link := appURL + "/" + teamID + "/v/li/" + id
	md := map[string]any{
		"list_id": id, "space": oneLine(l.space.Name), "space_id": string(l.space.ID),
		"archived": l.Archived, "override_statuses": l.OverrideStatuses, "url": link,
	}
	if md["space"] == "" {
		delete(md, "space")
	}
	if l.folder != nil {
		md["folder_id"] = string(l.folder.ID)
		if n := oneLine(l.folder.Name); n != "" {
			md["folder"] = n
		}
	}
	if names := statusNames(listStatuses(l)); len(names) > 0 {
		md["statuses"] = names
	}
	if p := priorityName(l.Priority); p != "" {
		md["priority"] = p
	}
	if d := millisDate(l.DueDate); d != "" {
		md["due_date"] = d
	}
	cols, linked, truncated := b.columns(l)
	if len(linked) > 0 {
		md["linked_lists"] = linked
	}
	if truncated {
		md["custom_fields_truncated"] = true
	}
	mrn := b.mrn(listType, id)
	description := describe(l.Content)
	if l.closed {
		description = ""
	}
	if !b.add(listType, named(l.Name, id), mrn, description, link, md) {
		return nil
	}
	if len(cols) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the custom fields of ClickUp list %s: %w", id, err)
		}
	}
	b.document(mrn, l.Content, l.closed)
	if l.folder != nil {
		b.edge(b.mrn(folderType, string(l.folder.ID)), mrn, containsEdge)
	} else {
		b.edge(b.mrn(spaceType, string(l.space.ID)), mrn, containsEdge)
	}
	for _, target := range linked {
		if b.listIDs[target] {
			b.edge(mrn, b.mrn(listType, target), referencesEdge)
		}
	}
	return nil
}

// listColumn is a custom field as a schema column: the canonical column plus what ClickUp says about its settings.
type listColumn struct {
	pluginsdk.Column
	FieldID          string   `json:"field_id"`
	Options          []string `json:"options,omitempty"`
	OptionsTruncated bool     `json:"options_truncated,omitempty"`
	LinkedList       string   `json:"linked_list,omitempty"`
	HiddenFromGuests bool     `json:"hidden_from_guests,omitempty"`
}

// columns turns a list's custom fields into schema columns, in ClickUp's order, and returns the lists its relationship fields link to.
func (b *builder) columns(l *list) ([]listColumn, []string, bool) {
	var out []listColumn
	var linked []string
	names := map[string]int{}
	for _, f := range l.fields {
		if n := oneLine(f.Name); n != "" {
			names[n]++
		}
	}
	truncated := false
	for i := range l.fields {
		f := &l.fields[i]
		name := oneLine(f.Name)
		if name == "" || f.ID == "" {
			continue
		}
		if len(out) == maxFields {
			truncated = true
			break
		}
		// Two fields with the same name keep their IDs, so schema column names stay unique.
		if names[name] > 1 {
			name += " (" + capText(oneLine(f.ID), 64) + ")"
		}
		col := listColumn{
			Column:           pluginsdk.Column{Name: name, DataType: oneLine(f.Type), Nullable: true},
			FieldID:          capText(oneLine(f.ID), 64),
			HiddenFromGuests: f.HideFromGuests,
		}
		switch f.Type {
		case fieldDropDown, fieldLabels:
			opts := slices.Clone(f.TypeConfig.Options)
			sort.SliceStable(opts, func(i, j int) bool { return orderLess(opts[i].Orderindex, opts[j].Orderindex) })
			for _, o := range opts {
				t := o.title()
				if t == "" || slices.Contains(col.Options, t) {
					continue
				}
				if len(col.Options) == maxOptions {
					col.OptionsTruncated = true
					break
				}
				col.Options = append(col.Options, t)
			}
		case fieldListRelationship:
			if target := f.linkedList(); target != "" {
				col.LinkedList = target
				if !slices.Contains(linked, target) {
					linked = append(linked, target)
				}
			}
		}
		out = append(out, col)
	}
	return out, linked, truncated
}

// orderLess orders by a numeric orderindex, keeping the API's order when either is missing.
func orderLess(a, b flexString) bool {
	var x, y float64
	if _, err := fmt.Sscan(string(a), &x); err != nil {
		return false
	}
	if _, err := fmt.Sscan(string(b), &y); err != nil {
		return false
	}
	return x < y
}

func statusNames(statuses []taskStatus) []string {
	ordered := slices.Clone(statuses)
	sort.SliceStable(ordered, func(i, j int) bool { return orderLess(ordered[i].Orderindex, ordered[j].Orderindex) })
	var out []string
	for _, s := range ordered {
		if n := oneLine(s.Status); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// enabledFeatures names the ClickApps a space turns on, sorted.
func enabledFeatures(features map[string]json.RawMessage) []string {
	var out []string
	for name, raw := range features {
		var f struct {
			Enabled bool `json:"enabled"`
		}
		if json.Unmarshal(raw, &f) == nil && f.Enabled && oneLine(name) != "" {
			out = append(out, oneLine(name))
		}
	}
	slices.Sort(out)
	return out
}

// priorityName reads a list's priority, sent as an object with a priority name, a bare string or null.
func priorityName(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var obj struct {
		Priority string `json:"priority"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return capText(oneLine(obj.Priority), 64)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return capText(oneLine(s), 64)
	}
	return ""
}

// members keeps member display names, sorted and capped, only when the config turns members on.
func (b *builder) members(md map[string]any, ms []member) {
	if !b.config.IncludeMembers {
		return
	}
	var names []string
	for _, m := range ms {
		if n := capText(oneLine(m.User.Username), 255); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if len(names) > maxMembers {
		names = names[:maxMembers]
		md["members_truncated"] = true
	}
	if len(names) > 0 {
		md["members"] = names
	}
}

func named(name, id string) string {
	if n := oneLine(name); n != "" {
		return n
	}
	return id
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "ClickUp", Icon: "clickup", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are known.
func (b *builder) edge(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	if b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// document keeps a description whole as documentation when the one-line description cannot hold it, or would show a closed text.
func (b *builder) document(mrn, text string, closed bool) {
	text = strings.TrimSpace(stripControl(text))
	if text == "" || !closed && text == describe(text) {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, maxDocBytes), Source: provider,
	})
}

// describe turns a description into one line.
func describe(text string) string {
	return capText(oneLine(text), maxDescriptionBytes)
}
