package assistant

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// standing answers as changeStands does for a change a build adds with RegisterOperations, by the operation's name. One whose card in describers offers an undo needs an entry here too, because without one its undo is always refused.
var standing = map[string]func(*describer) (stands, known bool){}

// changeStands reports whether what an approved change left is still there, so undoing it takes away nothing anyone did since. It compares only what the undo would write: the fields of an update, or the one tag, term or asset that was added or removed, so what other people added beside it survives. known is false when the person may not read it any more or the change is one that cannot be compared, and then it is not undone.
//
// The API has no conditional writes, so another person's edit can still land between this read and the undo that follows it at once. For an update that edit is overwritten; adding or removing one tag, term or asset never touches the others.
func changeStands(ctx context.Context, tr *transport, change *preparedCall, params map[string]string) (stands, known bool) {
	d := newDescriber(ctx, tr, change, params)
	switch change.op.Name {
	case "putUsersPreferences":
		var me struct {
			Preferences map[string]any `json:"preferences"`
		}
		next, _ := d.body["preferences"].(map[string]any)
		if len(next) == 0 || !d.get("/api/v1/users/me", &me) {
			return false, false
		}
		// Notification settings are kept kind by kind, so only the kinds the change named count
		if kinds, ok := next["notifications"].(map[string]any); ok {
			saved, _ := me.Preferences["notifications"].(map[string]any)
			if !sameFields(kinds, saved) {
				return false, true
			}
			next = maps.Clone(next)
			delete(next, "notifications")
		}
		return sameFields(next, me.Preferences), true
	case "postAssetsTagsID", "deleteAssetsTagsID":
		tag, _ := d.body["tag"].(string)
		a, ok := d.asset(d.params["id"])
		if !ok {
			return false, false
		}
		return slices.Contains(a.Tags, strings.TrimSpace(tag)) == (change.op.Name == "postAssetsTagsID"), true
	case "postAssetsTermsID", "deleteAssetsTermsID":
		var linked []struct {
			TermID string `json:"term_id"`
		}
		ids := d.termIDs()
		if len(ids) != 1 || !d.get("/api/v1/assets/terms/"+url.PathEscape(d.params["id"]), &linked) {
			return false, false
		}
		has := false
		for _, t := range linked {
			has = has || t.TermID == ids[0]
		}
		return has == (change.op.Name == "postAssetsTermsID"), true
	case opAddOwner, opRemoveOwner:
		return d.ownerStands(change.op.Name == opAddOwner)
	case "postProductsAssetsID":
		ids := asSlice(d.body["asset_ids"])
		if len(ids) != 1 {
			return false, false
		}
		id, _ := ids[0].(string)
		return d.inProduct(d.params["id"], id)
	case "deleteProductsAssetsIDAssetID":
		in, ok := d.inProduct(d.params["id"], d.params["assetId"])
		return ok && !in, ok
	case "putAssetsID", "putGlossaryID", "putProductsID", "updateSavedQuery", "putDocsPage", "putTeamsID":
		now := d.record(change.target)
		if now == nil || len(d.body) == 0 {
			return false, false
		}
		return sameFields(d.body, now), true
	}
	if stands, ok := standing[change.op.Name]; ok {
		return stands(d)
	}
	return false, false
}

// How things stand after an undo that nobody answered for.
type undoEnd int

const (
	undoUnknown undoEnd = iota
	// undoNotMade is when the change still stands.
	undoNotMade
	// undoMade is when what the undo writes is there. That the change is gone does not say so: someone may have changed the same thing since.
	undoMade
)

// howUndoEnded looks at whether an undo was made.
func howUndoEnded(ctx context.Context, tr *transport, a *Action, u *UndoRequest) undoEnd {
	change, params, err := restore(a)
	if err != nil || u == nil {
		return undoUnknown
	}
	if stands, known := changeStands(ctx, tr, change, params); !known {
		return undoUnknown
	} else if stands {
		return undoNotMade
	}
	p, err := prepare(apiCall{Operation: u.Operation, PathParams: u.PathParams, Query: u.Query, Body: u.Body})
	if err != nil {
		return undoUnknown
	}
	if back, known := changeStands(ctx, tr, p, u.PathParams); back && known {
		return undoMade
	}
	return undoUnknown
}

// sameFields reports whether now holds every field of written. Space around text does not count, since the API trims some of it.
func sameFields(written, now map[string]any) bool {
	for k, v := range written {
		if emptyValue(v) && emptyValue(now[k]) {
			continue
		}
		text, isText := v.(string)
		current, _ := now[k].(string)
		if isText && strings.TrimSpace(text) != strings.TrimSpace(current) {
			return false
		}
		if !isText && string(mustJSON(v)) != string(mustJSON(now[k])) {
			return false
		}
	}
	return true
}

// inProduct reports whether an asset was added to a data product by hand. It is not known when the person may not read the product or it has more assets than the API lists at once.
func (d *describer) inProduct(productID, assetID string) (in, known bool) {
	var r struct {
		Manual []string `json:"manual_assets"`
		ByRule []string `json:"dynamic_assets"`
		Total  int      `json:"total"`
	}
	if !d.get("/api/v1/products/resolved-assets/"+url.PathEscape(productID)+"?limit=100", &r) || len(r.Manual)+len(r.ByRule) < r.Total {
		return false, false
	}
	return slices.Contains(r.Manual, assetID), true
}

// restore is a stored change as the call it was made from, to read its record by.
func restore(a *Action) (*preparedCall, map[string]string, error) {
	byName, _, err := Operations()
	if err != nil {
		return nil, nil, err
	}
	op := byName[a.Operation]
	if op == nil {
		return nil, nil, fmt.Errorf("%s is no longer an operation", a.Operation)
	}
	path, _, _ := strings.Cut(a.Path, "?")
	want, got := strings.Split(op.Path, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return nil, nil, fmt.Errorf("%s is no longer at %s", a.Operation, path)
	}
	params := map[string]string{}
	for i, part := range want {
		if !strings.HasPrefix(part, "{") {
			continue
		}
		v, err := url.PathUnescape(got[i])
		if err != nil {
			return nil, nil, fmt.Errorf("reading the path of a change: %w", err)
		}
		params[strings.Trim(part, "{}")] = v
	}
	return &preparedCall{op: op, method: a.Method, target: a.Path, body: a.Body}, params, nil
}
