package trello

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	previewRows = 10
	// maxCellBytes caps one previewed cell.
	maxCellBytes = 1024
	// previewCardFields names the card fields the preview reads: never the description, members, attachments or checklists.
	previewCardFields = "id,name,idList,idLabels,due"
)

type previewCard struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	IDList           string   `json:"idList"`
	IDLabels         []string `json:"idLabels"`
	Due              *string  `json:"due"`
	CustomFieldItems []struct {
		IDCustomField string `json:"idCustomField"`
		IDValue       string `json:"idValue"`
		Value         *struct {
			Text    *string `json:"text"`
			Number  *string `json:"number"`
			Date    *string `json:"date"`
			Checked *string `json:"checked"`
		} `json:"value"`
	} `json:"customFieldItems"`
}

// FetchSampleData previews a board: up to ten of its open cards with each card's name, list, labels, due date and the text of its custom fields, in board order. It runs only when the config turns the preview on, and never reads a card's description, members or comments.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	if !config.EnablePreview {
		return nil, nil, status.Error(codes.FailedPrecondition, "the card preview is off for this pipeline; turn on enable_preview to read cards")
	}
	if a == nil || a.Type != boardType {
		return nil, nil, status.Error(codes.InvalidArgument, "only Trello boards can be previewed")
	}
	boardID, _ := a.Metadata["board_id"].(string)
	if !idPattern.MatchString(boardID) {
		return nil, nil, status.Error(codes.InvalidArgument, "the asset names no Trello board")
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-trello/preview")
	if err != nil {
		return nil, nil, err
	}

	var bd board
	base := "/boards/" + pathID(boardID)
	if err := c.get(ctx, base, url.Values{"fields": {"id,closed,idOrganization"}}, &bd); err != nil {
		if s := statusOf(err); s == http.StatusNotFound || s == http.StatusUnauthorized {
			return nil, nil, status.Errorf(codes.NotFound, "Trello has no board %s the token can see", boardID)
		}
		return nil, nil, fmt.Errorf("reading Trello board %s: %w", boardID, err)
	}
	if bd.ID != boardID {
		return nil, nil, status.Errorf(codes.NotFound, "Trello has no board %s the token can see", boardID)
	}
	if ok, err := inScope(ctx, c, config.Workspaces, bd.IDOrganization); err != nil {
		return nil, nil, err
	} else if !ok {
		return nil, nil, status.Errorf(codes.PermissionDenied, "board %s is not in a workspace this pipeline catalogs", boardID)
	}
	// Cards can sit in lists closed since, so list names come from every list, not only the open ones discovery keeps.
	var allLists []list
	if err := c.get(ctx, base+"/lists", url.Values{"filter": {"all"}, "fields": {listFields}}, &allLists); err != nil {
		return nil, nil, fmt.Errorf("reading the lists of Trello board %s: %w", boardID, err)
	}
	if err := c.get(ctx, base+"/labels", url.Values{"fields": {labelFields}, "limit": {maxLabelsAsked}}, &bd.labels); err != nil {
		return nil, nil, fmt.Errorf("reading the labels of Trello board %s: %w", boardID, err)
	}
	if err := c.get(ctx, base+"/customFields", nil, &bd.customFields); err != nil {
		return nil, nil, fmt.Errorf("reading the custom fields of Trello board %s: %w", boardID, err)
	}

	var cards []previewCard
	q := url.Values{"fields": {previewCardFields}, "customFieldItems": {"true"}, "limit": {fmt.Sprint(previewRows)}}
	if err := c.get(ctx, base+"/cards/open", q, &cards); err != nil {
		return nil, nil, fmt.Errorf("reading cards of Trello board %s: %w", boardID, err)
	}

	listName := map[string]string{}
	for _, l := range allLists {
		listName[l.ID] = oneLine(l.Name)
	}
	labelName := map[string]string{}
	for _, l := range bd.labels {
		n := oneLine(l.Name)
		if n == "" {
			n = oneLine(l.Color)
		}
		labelName[l.ID] = n
	}
	fields := columns(bd.customFields)
	names := []string{"Name", "List", "Labels", "Due"}
	optionText := map[string]string{}
	for _, f := range bd.customFields {
		for _, o := range f.options() {
			optionText[o.ID] = oneLine(o.Value.Text)
		}
	}
	for _, f := range fields {
		names = append(names, f.Name)
	}

	rows := make([][]any, 0, previewRows)
	for _, card := range cards {
		if len(rows) == previewRows {
			break
		}
		row := make([]any, len(names))
		row[0] = capText(oneLine(card.Name), maxCellBytes)
		row[1] = listName[card.IDList]
		var labels []string
		for _, id := range card.IDLabels {
			if n := labelName[id]; n != "" {
				labels = append(labels, n)
			}
		}
		row[2] = capText(strings.Join(labels, ", "), maxCellBytes)
		if card.Due != nil {
			row[3] = oneLine(*card.Due)
		}
		for _, item := range card.CustomFieldItems {
			j := slices.IndexFunc(fields, func(f fieldColumn) bool { return f.FieldID == item.IDCustomField })
			if j < 0 {
				continue
			}
			text := ""
			switch {
			case item.IDValue != "":
				text = optionText[item.IDValue]
			case item.Value == nil:
			case item.Value.Text != nil:
				text = *item.Value.Text
			case item.Value.Number != nil:
				text = *item.Value.Number
			case item.Value.Date != nil:
				text = *item.Value.Date
			case item.Value.Checked != nil:
				text = *item.Value.Checked
			}
			row[4+j] = capText(stripControl(text), maxCellBytes)
		}
		rows = append(rows, row)
	}
	return names, rows, nil
}

// inScope reports whether a workspace is one the config catalogs. A workspace configured by short name is looked up to compare IDs.
func inScope(ctx context.Context, c *client, configured []string, workspaceID string) (bool, error) {
	if len(configured) == 0 {
		return true, nil
	}
	if workspaceID == "" {
		return false, nil
	}
	for _, w := range configured {
		if strings.EqualFold(w, workspaceID) {
			return true, nil
		}
	}
	for _, w := range configured {
		if idPattern.MatchString(w) {
			continue
		}
		var org workspace
		if err := c.get(ctx, "/organizations/"+pathID(w), url.Values{"fields": {"id"}}, &org); err != nil {
			if statusOf(err) == http.StatusNotFound {
				continue
			}
			return false, fmt.Errorf("reading Trello workspace %s: %w", w, err)
		}
		if org.ID == workspaceID {
			return true, nil
		}
	}
	return false, nil
}
