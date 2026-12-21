package productboard

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	h      *hierarchy
	config *Config
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-productboard/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, h: newHierarchy(c), config: config, origin: origin}, nil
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

// Execute runs a write only if its target is still in the state its plan saw. Productboard has no conditional writes, so the check is a fresh read just before the write.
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
	case toolCreateFeature:
		return e.createFeature(ctx, req)
	case toolDeleteFeature:
		return e.deleteFeature(ctx, req)
	case toolUpdateStatus:
		return e.updateStatus(ctx, req)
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

// receipt proves a feature was made by create_feature with this token: an HMAC keyed by the token, over the feature ID. Nothing without the token can make one, so delete_feature cannot be pointed at anyone else's feature, or at the workspace's other features. A changed token makes older receipts unusable, which only means an old feature must be deleted by hand.
func receipt(token, featureID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-productboard feature receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(strings.ToLower(featureID)))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

// scoped reads an entity with the given fields and its chain up to its product, and refuses one outside the tools scope or archived.
func (e *engine) scoped(ctx context.Context, id string, fields []string) (*entity, []*entity, error) {
	ent, err := getEntity(ctx, e.c, strings.ToLower(id), fields)
	if err != nil {
		return nil, nil, err
	}
	e.h.remember(ent)
	chain, err := e.h.chain(ctx, ent)
	if err != nil {
		return nil, nil, err
	}
	if !e.config.Tools.writable(chain) {
		return nil, nil, fmt.Errorf("%s %s is under no product or component in the tools scope (%w): allow it in tools.products or tools.components", ent.Type, ent.ID, ErrOutOfScope)
	}
	if ent.archived() {
		return nil, nil, fmt.Errorf("%s %s is archived: %w", ent.Type, ent.ID, ErrState)
	}
	return ent, chain, nil
}

// scopedFeature reads a feature or subfeature with its name, status and whether it is archived, in scope.
func (e *engine) scopedFeature(ctx context.Context, id string) (*entity, error) {
	f, _, err := e.scoped(ctx, id, []string{"name", "status", "archived"})
	if err != nil {
		return nil, err
	}
	if f.Type != apiFeature && f.Type != apiSubfeature {
		return nil, fmt.Errorf("entity %s is a %s, not a feature: %w", f.ID, f.Type, ErrState)
	}
	return f, nil
}

func (e *engine) createFeature(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	parent, _, err := e.scoped(ctx, req.StringParam("parent_id"), []string{"name"})
	if err != nil {
		return nil, err
	}
	if parent.Type != apiProduct && parent.Type != apiComponent {
		return nil, fmt.Errorf("entity %s is a %s; features are created under a product or a component: %w", parent.ID, parent.Type, ErrState)
	}
	name := capText(oneLine(req.StringParam("name")), maxFeatureName)
	if name == "" {
		return nil, fmt.Errorf("name is empty once control characters and spaces are dropped: %w", ErrState)
	}
	want := oneLine(req.StringParam("status"))
	statuses, err := statusNames(ctx, e.c, apiFeature)
	if err != nil {
		return nil, err
	}
	if want != "" {
		match := matchStatus(statuses, want)
		if match == "" {
			return nil, fmt.Errorf("the workspace has no feature status %q; the tool never adds statuses: %w", want, ErrState)
		}
		want = match
	}
	p := &prepared{
		target:       parent.Type + "/" + parent.ID,
		kind:         kindParent,
		summary:      fmt.Sprintf("Create feature %q under %s %q", name, parent.Type, parent.name()),
		after:        map[string]string{"name": name, "status": want},
		precondition: "parent:" + digest(append([]string{parent.Type, fmt.Sprint(parent.archived())}, statuses...)...),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		fields := map[string]any{"name": name}
		if want != "" {
			fields["status"] = map[string]string{"name": want}
		}
		body := map[string]any{"data": map[string]any{
			"type":          apiFeature,
			"fields":        fields,
			"relationships": []any{map[string]any{"type": relParent, "target": map[string]string{"id": parent.ID}}},
		}}
		var made struct {
			Data reference `json:"data"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/entities", body, &made); err != nil {
			return nil, nil, err
		}
		id := strings.ToLower(made.Data.ID)
		if !uuidPattern.MatchString(id) {
			return nil, nil, fmt.Errorf("Productboard did not return the feature it created under %s %s", parent.Type, parent.ID)
		}
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteFeature, Params: map[string]any{"feature_id": id, "receipt": receipt(e.c.token, id)}}
		out := map[string]string{"feature_id": id, "name": name, "status": want}
		if made.Data.Links.HTML != nil && strings.HasPrefix(*made.Data.Links.HTML, "https://") {
			out["url"] = *made.Data.Links.HTML
		}
		return out, undo, nil
	}
	return p, nil
}

func (e *engine) deleteFeature(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := strings.ToLower(req.StringParam("feature_id"))
	// The receipt is checked before anything is read, so a feature the tools did not make is never looked at.
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(receipt(e.c.token, id))) {
		return nil, fmt.Errorf("feature %s is %w: the receipt does not match", id, ErrNotOurs)
	}
	f, err := e.scopedFeature(ctx, id)
	if err != nil {
		return nil, err
	}
	parent := f.parent()
	if f.Type != apiFeature || parent == nil {
		return nil, fmt.Errorf("feature %s is not a top-level feature: %w", id, ErrState)
	}
	p := &prepared{
		target:       "feature/" + f.ID,
		kind:         kindFeature,
		summary:      fmt.Sprintf("Delete feature %q", f.name()),
		before:       map[string]string{"name": f.name(), "status": f.status()},
		precondition: "feature:" + digest(f.status(), f.UpdatedAt, parent.ID),
		warnings:     []string{"Undoing creates a new feature with the same name and status; its description, links and notes are not restored."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/entities/"+f.ID, nil, nil); err != nil {
			return nil, nil, err
		}
		params := map[string]any{"parent_id": parent.ID, "name": capText(f.name(), maxFeatureName)}
		if s := f.status(); s != "" {
			params["status"] = s
		}
		return map[string]string{"deleted": f.ID}, &pluginsdk.ToolRequest{Tool: toolCreateFeature, Params: params}, nil
	}
	return p, nil
}

func (e *engine) updateStatus(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	// The scope check reads the feature first, so nothing about a feature outside the scope is read further.
	f, err := e.scopedFeature(ctx, req.StringParam("feature_id"))
	if err != nil {
		return nil, err
	}
	statuses, err := statusNames(ctx, e.c, f.Type)
	if err != nil {
		return nil, err
	}
	want := matchStatus(statuses, oneLine(req.StringParam("status")))
	if want == "" {
		return nil, fmt.Errorf("the workspace has no %s status %q; the tool never adds statuses: %w", f.Type, oneLine(req.StringParam("status")), ErrState)
	}
	previous := f.status()
	if previous == "" {
		return nil, fmt.Errorf("%s %s has no status to go back to: %w", f.Type, f.ID, ErrState)
	}
	if strings.EqualFold(previous, want) {
		return nil, fmt.Errorf("%s %s already has status %q: %w", f.Type, f.ID, want, ErrState)
	}
	p := &prepared{
		target:       "feature/" + f.ID,
		kind:         kindFeature,
		summary:      fmt.Sprintf("Change the status of %s %q from %q to %q", f.Type, f.name(), previous, want),
		before:       map[string]string{"status": previous},
		after:        map[string]string{"status": want},
		precondition: "status:" + digest(previous, f.UpdatedAt),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"data": map[string]any{"fields": map[string]any{"status": map[string]string{"name": want}}}}
		if err := e.c.write(ctx, http.MethodPatch, "/entities/"+f.ID, body, nil); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUpdateStatus, Params: map[string]any{"feature_id": f.ID, "status": previous}}
		return map[string]string{"status": want}, undo, nil
	}
	return p, nil
}
