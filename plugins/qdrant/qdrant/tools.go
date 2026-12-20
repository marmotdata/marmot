package qdrant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the write tools may change, on top of what the API key may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	Collections []string `json:"collections,omitempty" label:"Collections" description:"Collections that tools may snapshot, index and move aliases between. Empty allows none"`
	Aliases     []string `json:"aliases,omitempty" label:"Aliases" description:"Aliases that switch_alias may move. Empty allows none"`
}

const (
	// namePattern is the shape of a collection or alias name the tools accept: one path segment, never a path.
	namePattern = `[A-Za-z0-9_.-]+`
	// fieldPattern is the shape of a payload key, such as meta.brand or tags[].
	fieldPattern  = `[A-Za-z0-9_.\-\[\]]+`
	maxNameLength = 255
	// maxSnapshots bounds the snapshots create_snapshot lets a collection hold, so a task cannot fill the disk with them.
	maxSnapshots = 10
)

var nameRegexp = regexp.MustCompile(`^` + namePattern + `$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, n := range c.Collections {
		if !nameRegexp.MatchString(n) || len(n) > maxNameLength {
			return fmt.Errorf("tools.collections: %q is not a collection name", n)
		}
	}
	for _, n := range c.Aliases {
		if !nameRegexp.MatchString(n) || len(n) > maxNameLength {
			return fmt.Errorf("tools.aliases: %q is not an alias name", n)
		}
	}
	return nil
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindCollection pluginsdk.TargetKind = "qdrant/collection"
	kindAlias      pluginsdk.TargetKind = "qdrant/alias"
)

// Tool names.
const (
	toolCollectionInfo     = "get_collection_info"
	toolCountPoints        = "count_points"
	toolCreateSnapshot     = "create_snapshot"
	toolSwitchAlias        = "switch_alias"
	toolCreatePayloadIndex = "create_payload_index"
	toolDeletePayloadIndex = "delete_payload_index"
)

// fieldTypes are the payload index types create_payload_index takes, each with Qdrant's default settings.
var fieldTypes = []string{"keyword", "integer", "float", "bool", "geo", "datetime", "text", "uuid"}

var (
	errStale      = errors.New("the collection has changed since the tool was planned; plan it again")
	errOutOfScope = errors.New("outside the tools scope")
	errRefused    = errors.New("refused")
	errInvalid    = errors.New("invalid parameters")
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, args...))
}

var (
	collectionParam = pluginsdk.ToolParam{
		Name: "collection", Description: "Collection name, as the collection's collection_name metadata shows", Type: pluginsdk.ParamString,
		Required: true, MaxLength: maxNameLength, Pattern: namePattern,
	}
	fieldParam = pluginsdk.ToolParam{
		Name: "field", Description: "Payload key, such as category or meta.brand", Type: pluginsdk.ParamString,
		Required: true, MaxLength: 256, Pattern: fieldPattern,
	}
)

// ToolSpecs is the plugin's tool manifest. The reads return a collection's state and a point count. Each write changes one allow-listed collection or alias through one fixed Qdrant call: none creates or deletes a collection, writes or deletes points, or restores a snapshot.
func ToolSpecs() []pluginsdk.ToolSpec {
	optionalField := fieldParam
	optionalField.Required = false
	optionalField.Description = "Payload key to filter on. Set it with value to count only matching points"
	return []pluginsdk.ToolSpec{
		{
			Name: toolCollectionInfo, Version: 1,
			Title:         "Read a collection's state",
			Description:   "Returns a Qdrant collection's status, optimizer status, point, indexed vector and segment counts, vectors, indexed payload fields and aliases.",
			Targets:       []pluginsdk.TargetKind{kindCollection},
			Params:        []pluginsdk.ToolParam{collectionParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolCountPoints, Version: 1,
			Title:       "Count points",
			Description: "Counts the points in a Qdrant collection, or those whose payload field matches one value.",
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Params: []pluginsdk.ToolParam{
				collectionParam,
				optionalField,
				{Name: "value", Description: "Value the field must match", Type: pluginsdk.ParamString, MaxLength: 1024},
				{Name: "value_type", Description: "How to read value: keyword (the default), integer or bool", Type: pluginsdk.ParamEnum, Enum: []string{"keyword", "integer", "bool"}},
				{Name: "exact", Description: "Count exactly rather than estimate. Defaults to true", Type: pluginsdk.ParamBool},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name: toolCreateSnapshot, Version: 1,
			Title:       "Create a snapshot",
			Description: fmt.Sprintf("Creates a snapshot of a Qdrant collection on the server. Refused when the collection already holds %d snapshots.", maxSnapshots),
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Params:      []pluginsdk.ToolParam{collectionParam},
			// The collection itself is left as it was: the snapshot is an extra file beside it, and serving carries on while it is written.
			Reversibility: pluginsdk.ReversibilitySelfHealing,
			Risk:          pluginsdk.RiskBounded,
		},
		{
			Name: toolSwitchAlias, Version: 1,
			Title:       "Switch an alias to another collection",
			Description: "Points an existing alias at another collection in one atomic step, as in a blue-green reindex. Needs the alias and both collections in the tools settings, and is refused when the two collections' vectors differ or the new one's status is red. Undone by switching it back.",
			Targets:     []pluginsdk.TargetKind{kindAlias},
			Params: []pluginsdk.ToolParam{
				{Name: "alias", Description: "Alias name, as the alias's alias_name metadata shows", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameLength, Pattern: namePattern},
				{Name: "collection", Description: "Collection the alias should point at", Type: pluginsdk.ParamString, Required: true, MaxLength: maxNameLength, Pattern: namePattern},
			},
			// Reversible, but every reader of the alias sees the new collection's points at once.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolSwitchAlias,
		},
		{
			Name: toolCreatePayloadIndex, Version: 1,
			Title:         "Create a payload index",
			Description:   "Indexes a payload field of a Qdrant collection with the given type and Qdrant's default settings, so filters on it are fast. Undone by deleting the index.",
			Targets:       []pluginsdk.TargetKind{kindCollection},
			Params:        []pluginsdk.ToolParam{collectionParam, fieldParam, {Name: "field_type", Description: "Index type", Type: pluginsdk.ParamEnum, Required: true, Enum: fieldTypes}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeletePayloadIndex,
		},
		{
			Name: toolDeletePayloadIndex, Version: 1,
			Title:       "Delete a payload index",
			Description: "Deletes the index on a payload field of a Qdrant collection, so filters on the field slow down and a collection in strict mode refuses them. Undone by creating it again with the same type and Qdrant's default settings.",
			Targets:     []pluginsdk.TargetKind{kindCollection},
			Params:      []pluginsdk.ToolParam{collectionParam, fieldParam},
			// Reversible, but filters on the field slow down, and a collection in strict mode refuses them, until the index is back.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskCostly,
			Inverse:       toolCreatePayloadIndex,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

type toolEngine struct {
	c     *client
	scope ToolsConfig
}

func (s *Source) engine(ctx context.Context, rawConfig pluginsdk.RawConfig) (*toolEngine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	return &toolEngine{c: newSourceClient(ctx, config), scope: config.Tools}, nil
}

// PlanTool previews a write without making it.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.engine(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	p, err := e.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.engine(ctx, rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := e.execute(ctx, req)
	return result, wireError(err)
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var ae *apiError
	switch {
	case errors.Is(err, errStale), errors.Is(err, errRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &ae) && ae.Status == http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

func (e *toolEngine) allowCollection(name string) error {
	if !slices.Contains(e.scope.Collections, name) {
		return fmt.Errorf("%w: collection %q is not in tools.collections", errOutOfScope, name)
	}
	return nil
}

// toolPlan is a plan with what execute needs to make the change.
type toolPlan struct {
	pluginsdk.ToolPlan
	apply func(ctx context.Context) (*pluginsdk.ToolResult, error)
}

// precondition binds an execution to the state a plan saw: Qdrant has no version on a collection or alias, so it is a digest of the fields the tool depends on.
func precondition(state any) string {
	data, err := json.Marshal(state)
	if err != nil {
		panic(fmt.Sprintf("encoding a precondition: %v", err))
	}
	sum := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(sum[:16])
}

func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding a tool state: %v", err))
	}
	return data
}

func collectionTarget(name string) string { return "collection/" + name }

func (e *toolEngine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*toolPlan, error) {
	switch req.Tool {
	case toolCreateSnapshot:
		return e.planSnapshot(ctx, req.StringParam("collection"))
	case toolSwitchAlias:
		return e.planSwitchAlias(ctx, req.StringParam("alias"), req.StringParam("collection"))
	case toolCreatePayloadIndex:
		return e.planCreateIndex(ctx, req.StringParam("collection"), req.StringParam("field"), req.StringParam("field_type"))
	case toolDeletePayloadIndex:
		return e.planDeleteIndex(ctx, req.StringParam("collection"), req.StringParam("field"))
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *toolEngine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolCollectionInfo:
		return e.readInfo(ctx, req.StringParam("collection"))
	case toolCountPoints:
		return e.countPoints(ctx, req)
	}
	// A write: plan again against the collection as it is now, and refuse if that is not the state the caller approved.
	p, err := e.plan(ctx, req)
	if err != nil {
		if errors.Is(err, errRefused) {
			return nil, fmt.Errorf("%w: %v", errStale, err)
		}
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, errStale
	}
	// Qdrant has nowhere to record who made a change, so the run and actor go into the plugin's log.
	log.Info().Str("tool", req.Tool).Str("target", p.Target).Str("origin", req.Origin).Str("identity", req.Identity).Msg("Running Qdrant tool")
	return p.apply(ctx)
}

func (e *toolEngine) planSnapshot(ctx context.Context, name string) (*toolPlan, error) {
	if err := e.allowCollection(name); err != nil {
		return nil, err
	}
	info, err := e.c.getCollection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading Qdrant collection %s: %w", name, err)
	}
	snaps, err := e.c.listSnapshots(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("listing snapshots of Qdrant collection %s: %w", name, err)
	}
	if len(snaps) >= maxSnapshots {
		return nil, refuse("collection %s already holds %d snapshots; delete old ones first", name, len(snaps))
	}
	names := make([]string, 0, len(snaps))
	for _, s := range snaps {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	var warnings []string
	if info.Status == "red" {
		warnings = append(warnings, "the collection's status is red, so the snapshot may hold a damaged shard")
	}
	warnings = append(warnings, "the snapshot takes disk space on the Qdrant server close to the collection's size")
	summary := fmt.Sprintf("Create a snapshot of Qdrant collection %s", name)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: collectionTarget(name), TargetKind: kindCollection,
			Summary:      summary,
			Before:       raw(map[string]any{"snapshots": len(names)}),
			After:        raw(map[string]any{"snapshots": len(names) + 1}),
			Precondition: precondition(map[string]any{"collection": name, "snapshots": names}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			snap, err := e.c.createSnapshot(ctx, name)
			if err != nil {
				return nil, fmt.Errorf("creating a snapshot of Qdrant collection %s: %w", name, err)
			}
			return &pluginsdk.ToolResult{
				Target: collectionTarget(name), TargetKind: kindCollection,
				Summary: fmt.Sprintf("Created snapshot %s of Qdrant collection %s", snap.Name, name),
				Before:  raw(map[string]any{"snapshots": len(names)}),
				After:   raw(map[string]any{"snapshots": len(names) + 1, "snapshot": snap.Name}),
			}, nil
		},
	}, nil
}

// vectorShape is what a query against a collection depends on: each dense vector's size, distance and multivector setting, and each sparse vector's name.
func vectorShape(info *collectionInfo) (map[string]any, error) {
	vectors, err := vectorsMetadata(info.Config.Params.Vectors)
	if err != nil {
		return nil, err
	}
	dense := map[string]any{}
	for name, v := range vectors {
		params, _ := v.(map[string]any)
		dense[name] = map[string]any{"size": params["size"], "distance": params["distance"], "multivector_config": params["multivector_config"]}
	}
	sparse := make([]string, 0, len(info.Config.Params.SparseVectors))
	for name := range info.Config.Params.SparseVectors {
		sparse = append(sparse, name)
	}
	sort.Strings(sparse)
	return map[string]any{"dense": dense, "sparse": sparse}, nil
}

func (e *toolEngine) planSwitchAlias(ctx context.Context, aliasName, target string) (*toolPlan, error) {
	if !slices.Contains(e.scope.Aliases, aliasName) {
		return nil, fmt.Errorf("%w: alias %q is not in tools.aliases", errOutOfScope, aliasName)
	}
	if err := e.allowCollection(target); err != nil {
		return nil, err
	}
	aliases, err := e.c.listAliases(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Qdrant aliases: %w", err)
	}
	i := slices.IndexFunc(aliases, func(a alias) bool { return a.AliasName == aliasName })
	if i < 0 {
		return nil, refuse("alias %s does not exist; the tool only moves an existing alias", aliasName)
	}
	current := aliases[i].CollectionName
	if current == target {
		return nil, refuse("alias %s already points at %s", aliasName, target)
	}
	// The undo moves the alias back, so the collection it leaves must be in scope too.
	if err := e.allowCollection(current); err != nil {
		return nil, err
	}
	from, err := e.c.getCollection(ctx, current)
	if err != nil {
		return nil, fmt.Errorf("reading Qdrant collection %s: %w", current, err)
	}
	to, err := e.c.getCollection(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("reading Qdrant collection %s: %w", target, err)
	}
	fromShape, err := vectorShape(from)
	if err != nil {
		return nil, fmt.Errorf("reading the vectors of Qdrant collection %s: %w", current, err)
	}
	toShape, err := vectorShape(to)
	if err != nil {
		return nil, fmt.Errorf("reading the vectors of Qdrant collection %s: %w", target, err)
	}
	if string(raw(fromShape)) != string(raw(toShape)) {
		return nil, refuse("collections %s and %s have different vectors, so queries through alias %s would fail after the switch", current, target, aliasName)
	}
	if to.Status == "red" {
		return nil, refuse("collection %s has status red", target)
	}
	var warnings []string
	if to.Status != "green" {
		warnings = append(warnings, fmt.Sprintf("collection %s has status %s, so it is still optimising and searches may be slower", target, to.Status))
	}
	if to.PointsCount != nil && from.PointsCount != nil && *to.PointsCount < *from.PointsCount {
		warnings = append(warnings, fmt.Sprintf("collection %s holds %d points, fewer than the %d in %s", target, *to.PointsCount, *from.PointsCount, current))
	}
	summary := fmt.Sprintf("Point Qdrant alias %s at %s instead of %s", aliasName, target, current)
	aliasTarget := "alias/" + aliasName
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: aliasTarget, TargetKind: kindAlias,
			Summary:      summary,
			Before:       raw(map[string]any{"collection": current}),
			After:        raw(map[string]any{"collection": target}),
			Diff:         fmt.Sprintf("- %s -> %s\n+ %s -> %s\n", aliasName, current, aliasName, target),
			Precondition: precondition(map[string]any{"alias": aliasName, "from": current, "to": target, "shape": toShape}),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.switchAlias(ctx, aliasName, target); err != nil {
				return nil, fmt.Errorf("switching Qdrant alias %s: %w", aliasName, err)
			}
			return &pluginsdk.ToolResult{
				Target: aliasTarget, TargetKind: kindAlias,
				Summary: summary,
				Before:  raw(map[string]any{"collection": current}),
				After:   raw(map[string]any{"collection": target}),
				Undo:    &pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": aliasName, "collection": current}},
			}, nil
		},
	}, nil
}

// indexState is what the index tools look at: the indexed fields and their types.
func indexState(name string, info *collectionInfo) map[string]any {
	types := map[string]string{}
	for field, f := range info.PayloadSchema {
		types[field] = f.DataType
	}
	return map[string]any{"collection": name, "indexes": types}
}

func (e *toolEngine) planCreateIndex(ctx context.Context, name, field, fieldType string) (*toolPlan, error) {
	if err := e.allowCollection(name); err != nil {
		return nil, err
	}
	info, err := e.c.getCollection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading Qdrant collection %s: %w", name, err)
	}
	if f, ok := info.PayloadSchema[field]; ok {
		return nil, refuse("field %s of collection %s already has a %s index", field, name, f.DataType)
	}
	summary := fmt.Sprintf("Create a %s index on field %s of Qdrant collection %s", fieldType, field, name)
	warnings := []string{"Qdrant builds the index over every point; on a large collection this takes a while and uses CPU and memory"}
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: collectionTarget(name), TargetKind: kindCollection,
			Summary:      summary,
			Before:       raw(map[string]any{"field": field, "index": nil}),
			After:        raw(map[string]any{"field": field, "index": fieldType}),
			Diff:         fmt.Sprintf("+ index %s: %s\n", field, fieldType),
			Precondition: precondition(indexState(name, info)),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.createPayloadIndex(ctx, name, field, fieldType); err != nil {
				return nil, fmt.Errorf("creating an index on field %s of Qdrant collection %s: %w", field, name, err)
			}
			return &pluginsdk.ToolResult{
				Target: collectionTarget(name), TargetKind: kindCollection,
				Summary: summary,
				Before:  raw(map[string]any{"field": field, "index": nil}),
				After:   raw(map[string]any{"field": field, "index": fieldType}),
				Undo:    &pluginsdk.ToolRequest{Tool: toolDeletePayloadIndex, Params: map[string]any{"collection": name, "field": field}},
			}, nil
		},
	}, nil
}

func (e *toolEngine) planDeleteIndex(ctx context.Context, name, field string) (*toolPlan, error) {
	if err := e.allowCollection(name); err != nil {
		return nil, err
	}
	info, err := e.c.getCollection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading Qdrant collection %s: %w", name, err)
	}
	f, ok := info.PayloadSchema[field]
	if !ok {
		return nil, refuse("field %s of collection %s has no index", field, name)
	}
	// The undo recreates the index with create_payload_index, which takes only the plain types.
	if !slices.Contains(fieldTypes, f.DataType) {
		return nil, refuse("field %s of collection %s has a %s index, which this tool could not recreate", field, name, f.DataType)
	}
	warnings := []string{"filters on the field slow down until the index is back, and a collection in strict mode refuses them"}
	params := withoutNulls(f.Params)
	delete(params, "type")
	if len(params) > 0 {
		warnings = append(warnings, fmt.Sprintf("the index has settings beyond its type (%s); undoing recreates it with Qdrant's defaults", string(raw(params))))
	}
	summary := fmt.Sprintf("Delete the %s index on field %s of Qdrant collection %s", f.DataType, field, name)
	return &toolPlan{
		ToolPlan: pluginsdk.ToolPlan{
			Target: collectionTarget(name), TargetKind: kindCollection,
			Summary:      summary,
			Before:       raw(map[string]any{"field": field, "index": f.DataType}),
			After:        raw(map[string]any{"field": field, "index": nil}),
			Diff:         fmt.Sprintf("- index %s: %s\n", field, f.DataType),
			Precondition: precondition(indexState(name, info)),
			Warnings:     warnings,
		},
		apply: func(ctx context.Context) (*pluginsdk.ToolResult, error) {
			if err := e.c.deletePayloadIndex(ctx, name, field); err != nil {
				return nil, fmt.Errorf("deleting the index on field %s of Qdrant collection %s: %w", field, name, err)
			}
			return &pluginsdk.ToolResult{
				Target: collectionTarget(name), TargetKind: kindCollection,
				Summary:  summary,
				Before:   raw(map[string]any{"field": field, "index": f.DataType}),
				After:    raw(map[string]any{"field": field, "index": nil}),
				Undo:     &pluginsdk.ToolRequest{Tool: toolCreatePayloadIndex, Params: map[string]any{"collection": name, "field": field, "field_type": f.DataType}},
				Warnings: warnings[1:],
			}, nil
		},
	}, nil
}

// optimizerStatus reads Qdrant's "ok" or {"error": "..."}.
func optimizerStatus(raw json.RawMessage) (ok bool, message string) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s == "ok", s
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		return false, e.Error
	}
	return len(raw) == 0, string(raw)
}

func (e *toolEngine) readInfo(ctx context.Context, name string) (*pluginsdk.ToolResult, error) {
	info, err := e.c.getCollection(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading Qdrant collection %s: %w", name, err)
	}
	aliases, err := e.c.listAliases(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Qdrant aliases: %w", err)
	}
	vectors, err := vectorsMetadata(info.Config.Params.Vectors)
	if err != nil {
		return nil, fmt.Errorf("reading the vectors of Qdrant collection %s: %w", name, err)
	}
	ok, message := optimizerStatus(info.OptimizerStatus)
	optimizer := map[string]any{"ok": ok}
	if !ok {
		optimizer["error"] = message
	}
	fields := map[string]any{}
	for field, f := range info.PayloadSchema {
		entry := map[string]any{"data_type": f.DataType}
		if f.Points != nil {
			entry["points"] = *f.Points
		}
		fields[field] = entry
	}
	out, err := json.Marshal(map[string]any{
		"collection":            name,
		"status":                info.Status,
		"optimizer_status":      optimizer,
		"points_count":          info.PointsCount,
		"indexed_vectors_count": info.IndexedVectorsCount,
		"segments_count":        info.SegmentsCount,
		"vectors":               vectors,
		"payload_schema":        fields,
		"aliases":               nonNil(aliasesOf(aliases, name)),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{
		Target: collectionTarget(name), TargetKind: kindCollection,
		Summary: fmt.Sprintf("State of Qdrant collection %s", name),
		Output:  out,
		// Field and alias names are written by applications, and an optimizer error can quote them.
		Untrusted: true,
	}, nil
}

func (e *toolEngine) countPoints(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	name := req.StringParam("collection")
	field := req.StringParam("field")
	_, hasValue := req.Params["value"]
	if (field != "") != hasValue {
		return nil, fmt.Errorf("%w: field and value are set together or not at all", errInvalid)
	}
	exact := true
	if _, ok := req.Params["exact"]; ok {
		exact = req.BoolParam("exact")
	}
	var filter map[string]any
	if field != "" {
		value, err := matchValue(req.StringParam("value"), req.StringParam("value_type"))
		if err != nil {
			return nil, err
		}
		filter = map[string]any{"must": []any{map[string]any{"key": field, "match": map[string]any{"value": value}}}}
	}
	n, err := e.c.count(ctx, name, filter, exact)
	if err != nil {
		return nil, fmt.Errorf("counting points of Qdrant collection %s: %w", name, err)
	}
	output := map[string]any{"collection": name, "count": n, "exact": exact}
	summary := fmt.Sprintf("%d points in Qdrant collection %s", n, name)
	if field != "" {
		output["field"] = field
		output["value"] = req.StringParam("value")
		summary = fmt.Sprintf("%d points in Qdrant collection %s where %s matches", n, name, field)
	}
	out, err := json.Marshal(output)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{Target: collectionTarget(name), TargetKind: kindCollection, Summary: summary, Output: out}, nil
}

// matchValue types a match value as Qdrant's filter needs it.
func matchValue(value, valueType string) (any, error) {
	switch valueType {
	case "", "keyword":
		return value, nil
	case "integer":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: value %q is not a whole number", errInvalid, value)
		}
		return n, nil
	case "bool":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("%w: value %q is not true or false", errInvalid, value)
		}
		return b, nil
	}
	return nil, fmt.Errorf("%w: unknown value_type %q", errInvalid, valueType)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
