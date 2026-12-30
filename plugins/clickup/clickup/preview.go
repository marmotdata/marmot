package clickup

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

// previewSkipped are custom field types the preview leaves out: people, contact details, places, files and links to other tasks, which a preview has no need to show.
var previewSkipped = map[string]bool{
	"users": true, "email": true, "phone": true, "location": true, "attachment": true,
	"tasks": true, fieldListRelationship: true,
}

// previewTask decodes only what the preview shows. A task's description, assignees, creator, watchers and every other field ClickUp sends are dropped as the answer is decoded.
type previewTask struct {
	Name   string `json:"name"`
	Status struct {
		Status string `json:"status"`
	} `json:"status"`
	CustomFields []struct {
		ID    string          `json:"id"`
		Value json.RawMessage `json:"value"`
	} `json:"custom_fields"`
}

// FetchSampleData previews a list: its first ten tasks in ClickUp's default order, with the task name, its status and the text of each custom field. It runs only when the config turns the preview on. People, email, phone, location, attachment and relationship fields are left out.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	if !config.EnablePreview {
		return nil, nil, status.Error(codes.FailedPrecondition, "the task preview is off for this pipeline; turn on enable_preview to read tasks")
	}
	if a == nil || a.Type != listType {
		return nil, nil, status.Error(codes.InvalidArgument, "only ClickUp lists can be previewed")
	}
	listID, _ := a.Metadata["list_id"].(string)
	if !idPattern.MatchString(listID) {
		return nil, nil, status.Error(codes.InvalidArgument, "the asset names no ClickUp list")
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-clickup/preview")
	if err != nil {
		return nil, nil, err
	}
	if err := inScope(ctx, c, config, listID); err != nil {
		return nil, nil, err
	}
	if err := visible(ctx, c, config, listID, noList(listID)); err != nil {
		return nil, nil, err
	}

	fields, err := listFields(ctx, c, listID)
	if err != nil {
		return nil, nil, err
	}
	names := []string{"Name", "Status"}
	var shown []field
	for _, f := range fields {
		if previewSkipped[f.Type] || oneLine(f.Name) == "" || f.ID == "" {
			continue
		}
		names = append(names, oneLine(f.Name))
		shown = append(shown, f)
	}

	var out struct {
		Tasks []previewTask `json:"tasks"`
	}
	q := url.Values{"page": {"0"}, "subtasks": {"false"}, "include_closed": {"true"}}
	if err := c.get(ctx, "/list/"+listID+"/task", q, &out); err != nil {
		return nil, nil, fmt.Errorf("reading tasks of ClickUp list %s: %w", listID, err)
	}
	rows := make([][]any, 0, previewRows)
	for _, t := range out.Tasks {
		if len(rows) == previewRows {
			break
		}
		row := make([]any, len(names))
		row[0] = capText(oneLine(t.Name), maxCellBytes)
		row[1] = capText(oneLine(t.Status.Status), maxCellBytes)
		for _, v := range t.CustomFields {
			// Only the fields shown are kept, whatever else comes back.
			j := slices.IndexFunc(shown, func(f field) bool { return f.ID == v.ID })
			if j < 0 {
				continue
			}
			if text, ok := fieldText(&shown[j], v.Value); ok {
				row[j+2] = capText(text, maxCellBytes)
			}
		}
		rows = append(rows, row)
	}
	return names, rows, nil
}

// fieldText renders a custom field value as the text ClickUp shows: the option name of a drop-down, the label names of a labels field, a date for a date field and the value itself for scalars. Anything else is left blank.
func fieldText(f *field, raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	switch f.Type {
	case fieldDropDown:
		var v flexString
		if json.Unmarshal(raw, &v) != nil {
			return "", false
		}
		// A task names its option by orderindex; newer answers may use the option ID.
		for _, o := range f.TypeConfig.Options {
			if string(o.Orderindex) == string(v) || string(o.ID) == string(v) {
				return o.title(), true
			}
		}
		return "", false
	case fieldLabels:
		var ids []flexString
		if json.Unmarshal(raw, &ids) != nil {
			return "", false
		}
		var out []string
		for _, id := range ids {
			for _, o := range f.TypeConfig.Options {
				if string(o.ID) == string(id) {
					out = append(out, o.title())
				}
			}
		}
		return strings.Join(out, ", "), len(out) > 0
	case "date":
		var v flexString
		if json.Unmarshal(raw, &v) != nil {
			return "", false
		}
		d := millisDate(v)
		return d, d != ""
	}
	var scalar any
	if json.Unmarshal(raw, &scalar) != nil {
		return "", false
	}
	switch v := scalar.(type) {
	case string:
		return stripControl(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

// inScope refuses a list outside the spaces and workspaces the config catalogs. With neither set, every list the token can see is in scope.
func inScope(ctx context.Context, c *client, config *Config, listID string) error {
	if len(config.Spaces) == 0 && len(config.Workspaces) == 0 {
		return nil
	}
	var l struct {
		ID    flexString `json:"id"`
		Space struct {
			ID flexString `json:"id"`
		} `json:"space"`
	}
	if err := c.get(ctx, "/list/"+listID, nil, &l); err != nil {
		if statusOf(err) == 404 {
			return status.Errorf(codes.NotFound, "ClickUp has no list %s the token can see", listID)
		}
		return fmt.Errorf("reading ClickUp list %s: %w", listID, err)
	}
	spaceID := string(l.Space.ID)
	if len(config.Spaces) > 0 && !slices.Contains(config.Spaces, spaceID) {
		return status.Errorf(codes.PermissionDenied, "list %s is not in a space this pipeline catalogs", listID)
	}
	if len(config.Workspaces) == 0 {
		return nil
	}
	for _, ws := range config.Workspaces {
		var out struct {
			Spaces []struct {
				ID flexString `json:"id"`
			} `json:"spaces"`
		}
		for _, archived := range []string{"false", "true"} {
			if err := c.get(ctx, "/team/"+ws+"/space", url.Values{"archived": {archived}}, &out); err != nil {
				return fmt.Errorf("listing the spaces of ClickUp workspace %s: %w", ws, err)
			}
			for _, sp := range out.Spaces {
				if string(sp.ID) == spaceID {
					return nil
				}
			}
		}
	}
	return status.Errorf(codes.PermissionDenied, "list %s is not in a workspace this pipeline catalogs", listID)
}
