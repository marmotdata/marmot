package assistant

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// readyColumn puts a marker on a column where the asset's schema shows it, as the API would, so the card compares it with the markers it has. problem is what the model hears when the asset has no such column.
func readyColumn(ctx context.Context, tr *transport, c *apiCall) (problem string) {
	ops, list, err := Operations()
	if err != nil {
		return ""
	}
	if op := lookupOperation(ops, list, c.Operation); op == nil || op.Name != "putAssetsFieldAnnotationsID" {
		return ""
	}
	var body map[string]any
	if json.Unmarshal(c.Body, &body) != nil || body == nil {
		return ""
	}
	path, _ := body["path"].(string)
	key, _ := body["schema"].(string)
	path, key = strings.TrimSpace(path), strings.TrimSpace(key)
	var a struct {
		Schema map[string]string             `json:"schema"`
		Marked []assetdetail.FieldAnnotation `json:"field_annotations"`
	}
	if path == "" || !getJSON(ctx, tr, "/api/v1/assets/"+url.PathEscape(strings.TrimSpace(c.PathParams["id"])), &a) {
		return ""
	}
	for _, m := range a.Marked {
		if m.Schema == key && m.Path == path {
			return ""
		}
	}
	placed, name, _, err := assetdetail.Place(a.Schema, key, path)
	if err != nil {
		return "The person was not asked and nothing changed: " + strings.TrimPrefix(err.Error(), assetdetail.ErrInvalidInput.Error()+": ")
	}
	if placed != key || name != path {
		body["schema"], body["path"] = placed, name
		c.Body = mustJSON(body)
	}
	return ""
}
