package datahub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The plugin's only tool reads one entity's summary from DataHub. There are no write tools: the plugin never changes anything in DataHub.

const (
	kindEntity    pluginsdk.TargetKind = "datahub/entity"
	toolGetEntity                      = "get_entity"
)

// ToolSpecs is the plugin's tool manifest.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{{
		Name: toolGetEntity, Version: 1,
		Title:       "Read a DataHub entity",
		Description: "Returns the summary DataHub shows for one entity: its name, platform, description, owners, tags, glossary terms, domain and a link to its DataHub page.",
		Targets:     []pluginsdk.TargetKind{kindEntity},
		Params: []pluginsdk.ToolParam{{
			Name: "urn", Description: "DataHub URN of the entity, as the asset's datahub.urn metadata shows", Type: pluginsdk.ParamString,
			Required: true, MaxLength: 1024, Pattern: `urn:li:[A-Za-z]+:[^\s]+`,
		}},
		Reversibility: pluginsdk.ReversibilityReadOnly,
		Risk:          pluginsdk.RiskRead,
	}}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec { return ToolSpecs() }

// PlanTool refuses: the only tool reads, and reads are executed directly.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Errorf(codes.InvalidArgument, "%s only reads: execute it directly", req.Tool)
}

// ExecuteTool runs the read.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolGetEntity {
		return nil, status.Errorf(codes.InvalidArgument, "unknown tool %q", req.Tool)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	result, err := readEntity(ctx, config, req.StringParam("urn"))
	return result, wireError(err)
}

var errNotFound = errors.New("not found")

func readEntity(ctx context.Context, config *Config, urn string) (*pluginsdk.ToolResult, error) {
	var data struct {
		Entity *struct {
			common
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"entity"`
	}
	if err := config.newClient().query(ctx, opEntity, entityQuery, map[string]any{"urn": urn}, &data); err != nil {
		return nil, fmt.Errorf("reading DataHub entity %s: %w", urn, err)
	}
	if data.Entity == nil {
		return nil, fmt.Errorf("%w: DataHub has no entity %s", errNotFound, urn)
	}
	e := data.Entity

	c := newCollector(config)
	c.config.LinkToDataHub = true
	summary := map[string]any{
		"urn":            e.URN,
		"type":           e.Type,
		"name":           firstNonEmpty(displayName(e.common), e.Name, refName(e.URN, nil)),
		"platform":       platformName(e.common),
		"description":    description(e.common),
		"owners":         nonNil(ownerNames(e.Ownership)),
		"tags":           nonNil(tagNames(e.Tags)),
		"glossary_terms": nonNil(c.termNamesOf(e.GlossaryTerms)),
		"subtypes":       nonNil(subTypes(e.common)),
	}
	if e.Domain != nil {
		summary["domain"] = refName(e.Domain.Domain.URN, e.Domain.Domain.Properties)
	}
	if e.Properties != nil && webLink(e.Properties.ExternalURL) != "" {
		summary["external_url"] = webLink(e.Properties.ExternalURL)
	}
	if link := c.entityURL(kindFromType(e.Type), e.URN); link != "" {
		summary["url"] = link
	}

	out, err := json.Marshal(summary)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     "entity/" + e.URN,
		TargetKind: kindEntity,
		Summary:    fmt.Sprintf("DataHub entity %s", summary["name"]),
		Output:     out,
		// Descriptions, names and tags are text people write in DataHub.
		Untrusted: true,
	}, nil
}

// kindFromType maps DataHub's EntityType to the plugin's kind, for the UI route.
func kindFromType(t string) string {
	return map[string]string{
		"DATASET": kindDataset, "CONTAINER": kindContainer, "DASHBOARD": kindDashboard, "CHART": kindChart,
		"DATA_FLOW": kindDataFlow, "DATA_JOB": kindDataJob, "MLMODEL": kindMLModel, "GLOSSARY_TERM": "glossaryTerm",
	}[strings.ToUpper(t)]
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// wireError gives a failure the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	var ae *apiError
	switch {
	case errors.Is(err, errNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	return err
}
