package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/ownership"
)

// An asset's owners are added and removed one at a time, by id, with operations of their own. A person says "me" or a name, so a call may give either: Marmot finds the one person or team it means, and the card names them whatever the model wrote.

// Operations that change who owns an asset.
const (
	opAddOwner    = "postAssetsOwners"
	opRemoveOwner = "deleteAssetsOwners"
)

// notAsked begins what the model hears of a change that was not put to the person.
const notAsked fixedWords = "The person was not asked and nothing changed: "

// owner is a person or a team that may own an asset.
type owner struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

func (o owner) label() string { return flat(orRaw(strings.TrimSpace(o.Name), o.Username)) }

// ownerOf reads the owner a call gives, and gives a function that puts another in its place.
func ownerOf(c *apiCall) (kind, id string, set func(owner), ok bool) {
	ops, list, err := Operations()
	if err != nil {
		return "", "", nil, false
	}
	op := lookupOperation(ops, list, c.Operation)
	if op == nil {
		return "", "", nil, false
	}
	switch op.Name {
	case opAddOwner:
		var body map[string]any
		if json.Unmarshal(c.Body, &body) != nil {
			return "", "", nil, false
		}
		kind, _ = body["owner_type"].(string)
		id, _ = body["owner_id"].(string)
		return kind, id, func(o owner) {
			body["owner_type"], body["owner_id"] = o.Type, o.ID
			c.Body = mustJSON(body)
		}, true
	case opRemoveOwner:
		kind, _ = c.Query["owner_type"].(string)
		id, _ = c.Query["owner_id"].(string)
		return kind, id, func(o owner) { c.Query["owner_type"], c.Query["owner_id"] = o.Type, o.ID }, true
	}
	return "", "", nil, false
}

// nameOwner puts the id of the person or team a call means in it, and gives their name for its card. problem is what the model hears when it cannot tell whom that is.
func nameOwner(ctx context.Context, tr *transport, c *apiCall) (name string, problem spoken) {
	kind, id, set, ok := ownerOf(c)
	id = strings.TrimSpace(id)
	if !ok {
		return "", nil
	}
	if id == "" {
		return "", told("owner_id is required: me for the person asking, a username, a team's name or an id.")
	}
	var me struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Username string `json:"username"`
	}
	known := getJSON(ctx, tr, "/api/v1/users/me", &me) && me.ID != ""
	self := owner{ID: me.ID, Type: "user", Name: me.Name, Username: me.Username}
	if uuid.Validate(id) == nil {
		found := owner{}
		switch {
		case known && id == me.ID:
			found = self
		case kind == "team":
			if getJSON(ctx, tr, "/api/v1/teams/"+url.PathEscape(id), &found) {
				found.ID, found.Type = id, kind
			}
		default:
			if getJSON(ctx, tr, "/api/v1/users/"+url.PathEscape(id), &found) {
				found.ID, found.Type = id, "user"
			}
		}
		if found.label() == "" {
			found = currentOwner(ctx, tr, assetOwned(c), id)
		}
		if found.label() == "" {
			return "", told(notAsked + "no name was found for that owner_id, so they could not be told whom it is. Give the person's username or the team's name as owner_id instead, or me for the person asking.")
		}
		set(found)
		return found.label(), nil
	}
	if strings.EqualFold(id, "me") {
		if !known {
			return "", told(notAsked + "their own account could not be read.")
		}
		set(self)
		return self.label(), nil
	}
	var list struct {
		Owners []owner `json:"owners"`
	}
	if !getJSON(ctx, tr, "/api/v1/owners/search?limit=50&q="+url.QueryEscape(id), &list) {
		return "", told(notAsked+"people and teams could not be searched for %s.", id)
	}
	// The name is what the person knows someone by, so the type only settles which of two is meant
	exact := slices.DeleteFunc(slices.Clone(list.Owners), func(o owner) bool {
		return !strings.EqualFold(o.Name, id) && !strings.EqualFold(o.Username, id)
	})
	if len(exact) > 1 {
		if typed := slices.DeleteFunc(slices.Clone(exact), func(o owner) bool { return o.Type != kind }); len(typed) > 0 {
			exact = typed
		}
	}
	switch {
	case len(exact) == 1:
		set(exact[0])
		return exact[0].label(), nil
	case len(exact) > 1:
		return "", told(notAsked+"more than one is called %s:\n%s\nAsk which is meant, and give their username.", id, inTag(ownerList(exact)))
	case len(list.Owners) > 0:
		return "", told(notAsked+"nobody is called exactly %s; there is\n%s\nAsk which is meant unless it is plain.", id, inTag(ownerList(list.Owners)))
	}
	return "", told(notAsked+"there is no person or team called %s.", id)
}

// ownerList is a few people and teams as the model may name them.
func ownerList(owners []owner) string {
	parts := make([]string, 0, len(owners))
	for _, o := range owners[:min(len(owners), 5)] {
		text := o.Type + " " + o.label()
		if o.Username != "" && o.Username != o.label() {
			text += " (" + o.Username + ")"
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, ", ")
}

// assetOwned is the asset a call about an owner is about.
func assetOwned(c *apiCall) string {
	id, _ := c.Query["asset_id"].(string)
	return strings.TrimSpace(id)
}

func assetOwners(ctx context.Context, tr *transport, assetID string) (owners []owner, known bool) {
	var list struct {
		Owners []owner `json:"owners"`
	}
	known = assetID != "" && tr != nil && getJSON(ctx, tr, "/api/v1/assets/owners/?asset_id="+url.QueryEscape(assetID), &list)
	return list.Owners, known
}

func currentOwner(ctx context.Context, tr *transport, assetID, id string) owner {
	owners, _ := assetOwners(ctx, tr, assetID)
	if i := slices.IndexFunc(owners, func(o owner) bool { return o.ID == id }); i >= 0 {
		return owners[i]
	}
	return owner{}
}

// ownerChange is the asset and the owner a prepared change is about. The asset is in its query, as is the owner it removes.
func (d *describer) ownerChange() (assetID, kind, id string) {
	kind, _ = d.body["owner_type"].(string)
	id, _ = d.body["owner_id"].(string)
	return queryOf(d.p.target, "asset_id"), orRaw(kind, queryOf(d.p.target, "owner_type")), orRaw(id, queryOf(d.p.target, "owner_id"))
}

// assetOwner is the card of a change to who owns an asset.
func (d *describer) assetOwner(add bool) (*Display, *apiCall) {
	assetID, kind, id := d.ownerChange()
	a, _ := d.asset(assetID)
	owners, known := assetOwners(d.ctx, d.tr, assetID)
	name := d.p.owner
	had := false
	before, after := []string{}, []string{}
	for _, o := range owners {
		before = append(before, o.label())
		if o.ID == id {
			had = true
			name = orRaw(name, o.label())
			if !add {
				continue
			}
		}
		after = append(after, o.label())
	}
	if name == "" {
		name = "a person"
		if kind == "team" {
			name = "a team"
		}
	}
	if add && !had {
		after = append(after, name)
	}
	change := FieldChange{Field: "Owners", After: listOrNone(after)}
	if known {
		change.Before = listOrNone(before)
	} else {
		change.After = name
		if !add {
			change.After = "Without " + name
		}
	}
	query := map[string]any{"asset_id": assetID}
	if add {
		disp := &Display{Title: "Add " + name + " as an owner of " + a.name(), Verb: "Add owner", DoneTitle: "Added " + name + " as an owner of " + a.name(), Changes: []FieldChange{change}}
		if !known || had {
			return disp, nil
		}
		query["owner_type"], query["owner_id"] = kind, id
		return disp, &apiCall{Operation: opRemoveOwner, Query: query}
	}
	disp := &Display{Title: "Remove " + name + " as an owner of " + a.name(), Verb: "Remove owner", DoneTitle: "Removed " + name + " as an owner of " + a.name(), Changes: []FieldChange{change}}
	if !known || !had {
		return disp, nil
	}
	return disp, &apiCall{Operation: opAddOwner, Query: query, Body: mustJSON(map[string]string{"owner_type": kind, "owner_id": id})}
}

// ownerStands is changeStands for a change to who owns an asset.
func (d *describer) ownerStands(add bool) (stands, known bool) {
	assetID, _, id := d.ownerChange()
	owners, known := assetOwners(d.ctx, d.tr, assetID)
	return known && slices.ContainsFunc(owners, func(o owner) bool { return o.ID == id }) == add, known
}

// elsewhere names the operations that change what a body has no field for, such as an asset's owners in an update of the asset: those of the same part of the API with the field in their path.
func elsewhere(op *Operation, body, schema json.RawMessage) string {
	var fields map[string]any
	var s struct {
		Properties map[string]any `json:"properties"`
	}
	if json.Unmarshal(body, &fields) != nil || json.Unmarshal(schema, &s) != nil || len(s.Properties) == 0 {
		return ""
	}
	_, list, err := Operations()
	if err != nil {
		return ""
	}
	under := func(o *Operation) []string { return strings.Split(strings.TrimPrefix(o.Path, "/api/v1/"), "/") }
	var out []string
	for _, field := range orderedKeys(fields) {
		if _, ok := s.Properties[field]; ok {
			continue
		}
		word, _, _ := strings.Cut(field, "_")
		var names []string
		for _, o := range list {
			parts := under(o)
			if o.Effect != EffectRead && parts[0] == under(op)[0] && slices.ContainsFunc(parts[1:], func(p string) bool { return stem(p) == stem(word) }) {
				names = append(names, o.Name)
			}
		}
		if len(names) > 0 {
			out = append(out, field+" is changed with "+strings.Join(names, " or "))
		}
	}
	if len(out) == 0 {
		return ""
	}
	return ". " + strings.Join(out, "; ")
}

// peopleLists are the lists of owners and members in the API's answers, with the keys an element of one gives a person's id under.
var peopleLists = map[string][]string{"owners": {"id", "value"}, "members": {"user_id"}}

// ownersToAsk is an answer of the API without the people whose account is closed, as the catalog tools leave them out. Where that can't be read it is without any owner, member or person a source names.
func (s *Service) ownersToAsk(ctx context.Context, res *apiResult) *apiResult {
	if res == nil || res.Status >= 400 || !bytes.Contains(bytes.ToLower(res.Body), []byte("owner")) && !bytes.Contains(res.Body, []byte(`"members"`)) {
		return res
	}
	var body any
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if dec.Decode(&body) != nil {
		return res
	}
	idOf := func(list string, v any) string {
		o, _ := v.(map[string]any)
		for _, key := range peopleLists[list] {
			if id, _ := o[key].(string); uuid.Validate(id) == nil {
				return id
			}
		}
		return ""
	}
	var ids, names []string
	eachObject(body, func(o map[string]any) bool {
		for list := range peopleLists {
			people, _ := o[list].([]any)
			for _, v := range people {
				if id := idOf(list, v); id != "" {
					ids = append(ids, id)
				}
			}
		}
		if metadata, ok := o["metadata"].(map[string]any); ok {
			names = append(names, ownership.NamesIn(metadata)...)
		}
		return true
	})
	if len(ids)+len(names) == 0 {
		return res
	}
	var closed []string
	var err error
	if len(ids) > 0 {
		if closed, err = s.store.closedAccounts(ctx, ids); err != nil {
			log.Warn().Err(err).Msg("Could not read whether owners' accounts are closed, so the model is given no owners")
		}
	}
	accounts := ownership.ClosedAmong(ctx, s.store.db, names)
	if err == nil && len(closed) == 0 && accounts.None() {
		return res
	}
	eachObject(body, func(o map[string]any) bool {
		for list := range peopleLists {
			people, _ := o[list].([]any)
			switch {
			case len(people) == 0:
			case err == nil:
				o[list] = ownership.ToAsk(people, func(v any) bool { return slices.Contains(closed, idOf(list, v)) })
			case slices.ContainsFunc(people, func(v any) bool { return idOf(list, v) != "" }):
				delete(o, list)
			}
		}
		if metadata, ok := o["metadata"].(map[string]any); ok {
			o["metadata"] = accounts.Without(metadata)
		}
		return true
	})
	raw, err := json.Marshal(body)
	if err != nil {
		return res
	}
	return &apiResult{Status: res.Status, Body: raw}
}

// closedAccounts are those of ids that are people whose account is closed.
func (s *store) closedAccounts(ctx context.Context, ids []string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT u.id::text FROM users u WHERE u.id = ANY($1::uuid[]) AND `+ownership.ClosedSQL, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
