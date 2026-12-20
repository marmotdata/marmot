package neo4j

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tools are fixed statements. Every parameter is a plain name the manifest holds to a pattern, quoted with backticks where it is used, so no request can change what a statement does. The only changes are creating and dropping a range index the plugin names itself, marmot_<label>_<property>, on a database listed in writable_databases: an index never changes data, building one is bounded by the label's size and dropping it undoes it. A change is planned first, and its precondition is a digest of the label's indexes, which execution reads again and refuses on any difference.

const (
	toolIndexStatus  = "index_status"
	toolExplainProbe = "explain_property_lookup"
	toolCreateIndex  = "create_index"
	toolDropIndex    = "drop_index"
)

const (
	targetLabel        pluginsdk.TargetKind = "neo4j/label"
	targetRelationship pluginsdk.TargetKind = "neo4j/relationshiptype"
)

const (
	namePatternParam     = `^[A-Za-z_][A-Za-z0-9_]{0,63}$`
	databasePatternParam = `^[A-Za-z][A-Za-z0-9.-]{0,62}$`
	managedIndexPrefix   = "marmot_"
)

var (
	// ErrStale is returned when the label's indexes changed after the tool was planned.
	ErrStale = errors.New("the indexes changed since the tool was planned; plan it again")
	// ErrNoChange is returned when the index is already as the tool would leave it.
	ErrNoChange = errors.New("there is nothing to change")
	// ErrNotFound is returned when the index the tool manages does not exist.
	ErrNotFound = errors.New("not found")
	// ErrOutOfScope is returned for a database the pipeline does not catalogue, or may not change.
	ErrOutOfScope = errors.New("is outside what this pipeline may reach")
)

var (
	paramDatabase = pluginsdk.ToolParam{Name: "database", Description: "Database name.", Type: pluginsdk.ParamString, Required: true, MaxLength: 63, Pattern: databasePatternParam}
	paramLabel    = pluginsdk.ToolParam{Name: "label", Description: "Node label, exactly as Neo4j stores it.", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: namePatternParam}
	paramProperty = pluginsdk.ToolParam{Name: "property", Description: "Property name, exactly as Neo4j stores it.", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: namePatternParam}
	paramName     = pluginsdk.ToolParam{Name: "name", Description: "Node label or relationship type, exactly as Neo4j stores it.", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: namePatternParam}
	paramEntity   = pluginsdk.ToolParam{Name: "entity", Description: "Whether name is a node label or a relationship type.", Type: pluginsdk.ParamEnum, Required: true, Enum: []string{"node_label", "relationship_type"}}
)

// Tools lists the tools.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolIndexStatus, Version: 1, Title: "Index status",
			Description:   "Lists the indexes and constraints on a node label or relationship type, with each index's state and how far it has populated.",
			Targets:       []pluginsdk.TargetKind{targetLabel, targetRelationship},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramEntity, paramName},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolExplainProbe, Version: 1, Title: "Explain a property lookup",
			Description:   "Shows the plan Neo4j would use to find nodes of a label by one property, and whether it uses an index.",
			Targets:       []pluginsdk.TargetKind{targetLabel},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramLabel, paramProperty},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolCreateIndex, Version: 1, Title: "Create index",
			Description:   "Creates a range index on one property of a node label, named marmot_<label>_<property>. Neo4j builds it in the background. Undone by dropping it.",
			Targets:       []pluginsdk.TargetKind{targetLabel},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramLabel, paramProperty},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolDropIndex,
		},
		{
			Name: toolDropIndex, Version: 1, Title: "Drop index",
			Description:   "Drops the range index create_index made on one property of a node label. Other indexes are never dropped. Undone by creating it again.",
			Targets:       []pluginsdk.TargetKind{targetLabel},
			Params:        []pluginsdk.ToolParam{paramDatabase, paramLabel, paramProperty},
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded, Inverse: toolCreateIndex,
		},
	}
}

// labelIndexesQuery lists the node indexes on one label.
const labelIndexesQuery = `SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, state, owningConstraint
WHERE entityType = 'NODE' AND $label IN labelsOrTypes
RETURN name, type, labelsOrTypes, properties, state, owningConstraint ORDER BY name`

// observed is the managed index's state as a plan read it.
type observed struct {
	target string
	label  string
	state  map[string]any
}

func (o *observed) digest() string {
	raw, _ := json.Marshal(o.state)
	sum := sha256.Sum256(append([]byte(o.target+"\x00"), raw...))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func managedIndexName(label, property string) string {
	return managedIndexPrefix + label + "_" + property
}

// readIndexes reads the label's indexes. covering lists every online or building range index on exactly the property, the managed one or a constraint's included; managed is set when the managed name exists, with its shape.
func readIndexes(ctx context.Context, c conn, cfg *Config, req pluginsdk.ToolRequest) (*observed, error) {
	db, label, prop := req.StringParam("database"), req.StringParam("label"), req.StringParam("property")
	rows, err := c.read(ctx, db, labelIndexesQuery, map[string]any{"label": label})
	if err != nil {
		return nil, fmt.Errorf("reading the indexes on %s: %w", label, err)
	}
	managedName := managedIndexName(label, prop)
	covering := []string{}
	var managed map[string]any
	for _, r := range rows {
		exact := text(r, "type") == "RANGE" && slices.Equal(texts(r, "labelsOrTypes"), []string{label}) && slices.Equal(texts(r, "properties"), []string{prop})
		if exact {
			covering = append(covering, text(r, "name"))
		}
		if text(r, "name") == managedName {
			managed = map[string]any{"name": managedName, "type": text(r, "type"), "properties": texts(r, "properties"), "exact": exact, "owned_by_constraint": text(r, "owningConstraint") != ""}
		}
	}
	// The digest also covers an index with the managed name on another label, which the label filter above would miss.
	if managed == nil {
		others, err := c.read(ctx, db, "SHOW INDEXES YIELD name, labelsOrTypes WHERE name = $name RETURN name, labelsOrTypes", map[string]any{"name": managedName})
		if err != nil {
			return nil, fmt.Errorf("reading index %s: %w", managedName, err)
		}
		if len(others) > 0 {
			managed = map[string]any{"name": managedName, "labels": texts(others[0], "labelsOrTypes"), "exact": false}
		}
	}
	state := map[string]any{"index": managedName, "exists": managed != nil, "covering_indexes": covering}
	if managed != nil {
		state["managed"] = managed
	}
	return &observed{target: cfg.assetMRN(typeLabel, db, label), label: label + "." + prop + " in " + db, state: state}, nil
}

// planChange says what a write tool would do from what readIndexes saw.
func planChange(tool string, o *observed, req pluginsdk.ToolRequest) (after map[string]any, summary string, warnings []string, err error) {
	name := managedIndexName(req.StringParam("label"), req.StringParam("property"))
	exists, _ := o.state["exists"].(bool)
	covering, _ := o.state["covering_indexes"].([]string)
	switch tool {
	case toolCreateIndex:
		if exists {
			return nil, "", nil, fmt.Errorf("index %s already exists: %w", name, ErrNoChange)
		}
		if len(covering) > 0 {
			return nil, "", nil, fmt.Errorf("%s is already covered by index %s: %w", o.label, strings.Join(covering, ", "), ErrNoChange)
		}
		return map[string]any{"exists": true, "covering_indexes": []string{name}}, "Create range index " + name + " on " + o.label,
			[]string{"Neo4j builds the index in the background, reading every node with the label; on a large label this adds load until it is online."}, nil
	case toolDropIndex:
		managed, _ := o.state["managed"].(map[string]any)
		if !exists {
			return nil, "", nil, fmt.Errorf("index %s: %w", name, ErrNotFound)
		}
		if exact, _ := managed["exact"].(bool); !exact || managed["owned_by_constraint"] == true {
			return nil, "", nil, fmt.Errorf("index %s is not the range index create_index makes on %s, so it is left alone", name, o.label)
		}
		rest := []string{}
		for _, c := range covering {
			if c != name {
				rest = append(rest, c)
			}
		}
		return map[string]any{"exists": false, "covering_indexes": rest}, "Drop range index " + name + " on " + o.label,
			[]string{"Queries that look nodes up by this property fall back to scanning the label until the index is created again."}, nil
	}
	return nil, "", nil, fmt.Errorf("%s has nothing to plan", tool)
}

func changeStatement(tool string, req pluginsdk.ToolRequest) string {
	label, prop := req.StringParam("label"), req.StringParam("property")
	name := quoteName(managedIndexName(label, prop))
	if tool == toolCreateIndex {
		return fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.%s)", name, quoteName(label), quoteName(prop))
	}
	return "DROP INDEX " + name
}

func (s *Source) toolSession(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*Config, conn, error) {
	cfg, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	db := req.StringParam("database")
	if !cfg.wantDatabase(db) {
		return nil, nil, fmt.Errorf("database %s %w", db, ErrOutOfScope)
	}
	if (req.Tool == toolCreateIndex || req.Tool == toolDropIndex) && !cfg.writable(db) {
		return nil, nil, fmt.Errorf("database %s is not in writable_databases, so tools may not change it: %w", db, ErrOutOfScope)
	}
	c, err := s.open(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	return cfg, c, nil
}

// PlanTool reads a write tool's target and says what running it would change.
func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	plan, err := s.planTool(ctx, raw, req)
	return plan, wireError(err)
}

func (s *Source) planTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if req.Tool != toolCreateIndex && req.Tool != toolDropIndex {
		return nil, fmt.Errorf("%s has nothing to plan", req.Tool)
	}
	cfg, c, err := s.toolSession(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	defer c.close(ctx)
	o, err := readIndexes(ctx, c, cfg, req)
	if err != nil {
		return nil, err
	}
	after, summary, warnings, err := planChange(req.Tool, o, req)
	if err != nil {
		return nil, err
	}
	plan := &pluginsdk.ToolPlan{Target: o.target, TargetKind: targetLabel, Summary: summary, Precondition: o.digest(), Warnings: warnings}
	plan.Before, _ = json.Marshal(o.state)
	plan.After, _ = json.Marshal(after)
	plan.Diff = changeStatement(req.Tool, req)
	return plan, nil
}

// ExecuteTool runs a read tool, or a write tool whose target is still as planned.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	result, err := s.executeTool(ctx, raw, req)
	return result, wireError(err)
}

func (s *Source) executeTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	cfg, c, err := s.toolSession(ctx, raw, req)
	if err != nil {
		return nil, err
	}
	defer c.close(ctx)
	switch req.Tool {
	case toolIndexStatus:
		return indexStatus(ctx, c, cfg, req)
	case toolExplainProbe:
		return explainLookup(ctx, c, cfg, req)
	case toolCreateIndex, toolDropIndex:
	default:
		return nil, fmt.Errorf("tool %q is not one of this plugin's tools", req.Tool)
	}
	o, err := readIndexes(ctx, c, cfg, req)
	if err != nil {
		return nil, err
	}
	if o.digest() != req.Precondition {
		return nil, fmt.Errorf("%s: %w", o.label, ErrStale)
	}
	after, summary, warnings, err := planChange(req.Tool, o, req)
	if err != nil {
		return nil, err
	}
	meta := map[string]any{
		"app":             "marmot",
		"marmot_origin":   stampPattern.ReplaceAllString(req.Origin, "_"),
		"marmot_identity": stampPattern.ReplaceAllString(req.Identity, "_"),
	}
	if err := c.write(ctx, req.StringParam("database"), changeStatement(req.Tool, req), meta); err != nil {
		return nil, fmt.Errorf("%s: %w", summary, err)
	}
	result := &pluginsdk.ToolResult{Target: o.target, TargetKind: targetLabel, Summary: summary, Warnings: warnings}
	result.Before, _ = json.Marshal(o.state)
	result.After, _ = json.Marshal(after)
	inverse := toolDropIndex
	if req.Tool == toolDropIndex {
		inverse = toolCreateIndex
	}
	result.Undo = &pluginsdk.ToolRequest{Tool: inverse, Params: req.Params}
	return result, nil
}

func indexStatus(ctx context.Context, c conn, cfg *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	db, name := req.StringParam("database"), req.StringParam("name")
	entityType, target, kind := "NODE", cfg.assetMRN(typeLabel, db, name), targetLabel
	if req.StringParam("entity") == "relationship_type" {
		entityType, target, kind = "RELATIONSHIP", cfg.assetMRN(typeRelationship, db, name), targetRelationship
	}
	params := map[string]any{"entity": entityType, "name": name}
	indexes, err := c.read(ctx, db, `SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, state, populationPercent, owningConstraint
WHERE entityType = $entity AND $name IN labelsOrTypes
RETURN name, type, properties, state, populationPercent, owningConstraint ORDER BY name`, params)
	if err != nil {
		return nil, fmt.Errorf("reading the indexes on %s: %w", name, err)
	}
	constraints, err := c.read(ctx, db, `SHOW CONSTRAINTS YIELD name, type, entityType, labelsOrTypes, properties
WHERE entityType = $entity AND $name IN labelsOrTypes
RETURN name, type, properties ORDER BY name`, params)
	if err != nil {
		return nil, fmt.Errorf("reading the constraints on %s: %w", name, err)
	}
	out := map[string]any{"indexes": []any{}, "constraints": []any{}}
	list := []any{}
	for _, r := range indexes {
		item := map[string]any{"name": text(r, "name"), "type": text(r, "type"), "properties": texts(r, "properties"), "state": text(r, "state"), "population_percent": r["populationPercent"]}
		if owner := text(r, "owningConstraint"); owner != "" {
			item["constraint"] = owner
		}
		list = append(list, item)
	}
	out["indexes"] = list
	list = []any{}
	for _, r := range constraints {
		list = append(list, map[string]any{"name": text(r, "name"), "type": text(r, "type"), "properties": texts(r, "properties")})
	}
	out["constraints"] = list
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Indexes and constraints on " + name + " in " + db, Output: raw}, nil
}

func explainLookup(ctx context.Context, c conn, cfg *Config, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	db, label, prop := req.StringParam("database"), req.StringParam("label"), req.StringParam("property")
	ex, err := c.explain(ctx, db, fmt.Sprintf("MATCH (n:%s) WHERE n.%s = '' RETURN n", quoteName(label), quoteName(prop)))
	if err != nil {
		return nil, fmt.Errorf("explaining a lookup of %s.%s: %w", label, prop, err)
	}
	operators := []string{}
	usesIndex := false
	var walk func(n *planNode)
	walk = func(n *planNode) {
		if n == nil {
			return
		}
		op := n.Operator
		if i := strings.IndexByte(op, '@'); i >= 0 {
			op = op[:i]
		}
		if strings.Contains(op, "IndexSeek") || strings.Contains(op, "IndexScan") {
			usesIndex = true
		}
		if n.Details != "" {
			op += ": " + n.Details
		}
		operators = append(operators, op)
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(ex.plan)
	raw, err := json.Marshal(map[string]any{"uses_index": usesIndex, "operators": operators})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: cfg.assetMRN(typeLabel, db, label), TargetKind: targetLabel, Summary: "Plan for a lookup of " + label + "." + prop + " in " + db, Output: raw}, nil
}

func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok && status.Code(err) != codes.Unknown {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNoChange):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}
