package lineage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/rs/zerolog/log"
)

const tooManyRelations = "These two assets already have too many links of unusual types. Use a type such as FEEDS or DEPENDS_ON, or delete one of them first"

// @Summary Get direct lineage by ID
// @Description Get a specific direct lineage connection by its ID
// @Tags lineage
// @Accept json
// @Produce json
// @Param id path string true "Edge ID" format(uuid)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} lineage.LineageEdge
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getLineageDirectID
// @Router /api/v1/lineage/direct/{id} [get]
func (h *Handler) getDirectLineage(w http.ResponseWriter, r *http.Request) {
	// Extract ID from path
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		common.RespondError(w, http.StatusBadRequest, "Edge ID is required")
		return
	}
	edgeID := parts[len(parts)-1]

	log.Info().
		Str("edge_id", edgeID).
		Str("method", r.Method).
		Str("path", r.URL.Path).
		Msg("Getting direct lineage connection")

	edge, err := h.lineageService.GetDirectLineage(r.Context(), edgeID)
	if err != nil {
		log.Error().Err(err).
			Str("edge_id", edgeID).
			Msg("Failed to get direct lineage")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get lineage")
		return
	}

	if edge == nil {
		common.RespondError(w, http.StatusNotFound, "Lineage edge not found")
		return
	}

	if isVisitor(r) {
		edge.DeclaredBy = ""
	}
	h.lookups.Record(r.Context(), lookups.CategoryLineage)

	common.RespondJSON(w, http.StatusOK, edge)
}

// @Summary Create direct lineage
// @Description Create a direct lineage connection between two assets and returns the created edge
// @Tags lineage
// @Accept json
// @Produce json
// @Param edge body lineage.LineageEdge true "Lineage edge to create"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} lineage.LineageEdge
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postLineageDirect
// @Router /api/v1/lineage/direct [post]
func (h *Handler) createDirectLineage(w http.ResponseWriter, r *http.Request) {
	var edge lineage.LineageEdge
	if err := json.NewDecoder(r.Body).Decode(&edge); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	log.Info().
		Str("source", edge.Source).
		Str("target", edge.Target).
		Str("method", r.Method).
		Str("path", r.URL.Path).
		Str("remote_addr", r.RemoteAddr).
		Msg("Creating direct lineage connection")

	// Use edge.Type if provided, otherwise default to empty string
	lineageType := ""
	if edge.Type != "" {
		lineageType = edge.Type
	}
	edgeID, err := h.lineageService.CreateDeclaredLineage(sending(r), edge.Source, edge.Target, lineageType, edge.JobMRN, declarerOf(r), edge.ColumnLineage)
	if err != nil {
		log.Error().Err(err).
			Str("source", edge.Source).
			Str("target", edge.Target).
			Msg("Failed to create direct lineage")
		if errors.Is(err, asset.ErrAssetNotFound) {
			common.RespondError(w, http.StatusNotFound, "Source or target asset not found")
			return
		}
		if errors.Is(err, lineage.ErrManyRelations) {
			common.RespondError(w, http.StatusBadRequest, tooManyRelations)
			return
		}
		common.RespondError(w, http.StatusInternalServerError, "Failed to create lineage")
		return
	}

	edge.ID = edgeID
	common.RespondJSON(w, http.StatusOK, edge)
}

// @Summary Delete direct lineage
// @Description Delete a direct lineage connection by its ID
// @Tags lineage
// @Accept json
// @Produce json
// @Param id path string true "Edge ID" format(uuid)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 "OK"
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteLineageDirectID
// @Router /api/v1/lineage/direct/{id} [delete]
func (h *Handler) deleteDirectLineage(w http.ResponseWriter, r *http.Request) {
	// Extract the ID from the path
	//TODO: Move to Chi
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		common.RespondError(w, http.StatusBadRequest, "Edge ID is required")
		return
	}
	edgeID := parts[len(parts)-1]

	log.Info().
		Str("edge_id", edgeID).
		Str("method", r.Method).
		Str("path", r.URL.Path).
		Str("remote_addr", r.RemoteAddr).
		Msg("Deleting direct lineage connection")

	edge, err := h.lineageService.GetDirectLineage(r.Context(), edgeID)
	if err == nil && edge == nil {
		common.RespondError(w, http.StatusNotFound, "Lineage edge not found")
		return
	}
	if err == nil {
		err = h.lineageService.DeleteDirectLineage(r.Context(), edgeID)
	}
	if err != nil {
		log.Error().Err(err).
			Str("edge_id", edgeID).
			Msg("Failed to delete direct lineage")
		common.RespondError(w, http.StatusInternalServerError, "Failed to delete lineage")
		return
	}

	w.WriteHeader(http.StatusOK)
}

// @Summary Get asset lineage
// @Description Get upstream and downstream lineage for a specific asset. Edges with the origin linked are links to assets of other sources that the caller may see, which Marmot made because one names the other.
// @Tags lineage
// @Accept json
// @Produce json
// @Param id path string true "Asset ID" format(uuid)
// @Param limit query int false "Maximum depth of lineage graph" default(10)
// @Param direction query string false "Direction of lineage (upstream, downstream, or both)" Enums(upstream, downstream, both) default(both)
// @Param exclude_types query string false "Comma separated edge types to leave out, for example CONTAINS to see data flow without structure"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} lineage.LineageResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getLineageAssetsID
// @Router /api/v1/lineage/assets/{id} [get]
func (h *Handler) getAssetLineage(w http.ResponseWriter, r *http.Request) {
	// Extract the asset ID from the path
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 4 {
		common.RespondError(w, http.StatusBadRequest, "Asset ID is required")
		return
	}
	assetID := parts[len(parts)-1]

	limit := 10
	limitStr := r.URL.Query().Get("limit")
	if limitStr == "" {
		limitStr = r.URL.Query().Get("depth") // legacy alias
	}
	if limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 {
			limit = l
		}
	}

	direction := r.URL.Query().Get("direction")
	if direction == "" {
		direction = "both"
	}

	excludeTypes := parseEdgeTypes(r.URL.Query().Get("exclude_types"))

	viewer, _ := common.PrincipalFromContext(r.Context())
	lineageResp, err := assetlinks.NewLineage(h.lineageService, h.links).Around(r.Context(), viewer, assetID, limit, direction)
	if err != nil {
		log.Error().Err(err).
			Str("asset_id", assetID).
			Int("limit", limit).
			Str("direction", direction).
			Msg("Failed to get asset lineage")

		if errors.Is(err, asset.ErrAssetNotFound) {
			common.RespondError(w, http.StatusNotFound, "Asset not found")
			return
		}

		common.RespondError(w, http.StatusInternalServerError, "Failed to get asset lineage")
		return
	}

	if len(excludeTypes) > 0 {
		lineageResp = withoutEdgeTypes(lineageResp, excludeTypes, assetID)
	}

	h.lookups.Record(r.Context(), lookups.CategoryLineage)

	list := make([]*asset.Asset, len(lineageResp.Nodes))
	for i, n := range lineageResp.Nodes {
		list[i] = n.Asset
	}
	for i, a := range common.ForReader(r.Context(), h.measured, list...) {
		lineageResp.Nodes[i].Asset = a
	}
	if isVisitor(r) {
		for i := range lineageResp.Edges {
			lineageResp.Edges[i].DeclaredBy = ""
		}
	}
	common.RespondJSON(w, http.StatusOK, lineageResp)
}

// parseEdgeTypes reads a comma separated edge type list, upper-cased so
// callers can write either "contains" or "CONTAINS".
func parseEdgeTypes(raw string) map[string]bool {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	types := make(map[string]bool)
	for _, t := range strings.Split(raw, ",") {
		if t = strings.ToUpper(strings.TrimSpace(t)); t != "" {
			types[t] = true
		}
	}
	return types
}

// withoutEdgeTypes drops edges of the given types and the nodes left
// with nothing to connect to. Most of a catalog's lineage is structural
// containment, so hiding it is what makes the data flow legible.
func withoutEdgeTypes(resp *lineage.LineageResponse, exclude map[string]bool, rootID string) *lineage.LineageResponse {
	edges := make([]lineage.LineageEdge, 0, len(resp.Edges))
	connected := map[string]bool{rootID: true}

	for _, edge := range resp.Edges {
		if exclude[strings.ToUpper(edge.Type)] {
			continue
		}
		edges = append(edges, edge)
		connected[edge.Source] = true
		connected[edge.Target] = true
	}

	nodes := make([]lineage.LineageNode, 0, len(resp.Nodes))
	for _, node := range resp.Nodes {
		if connected[node.ID] || (node.Asset != nil && node.Asset.MRN != nil && connected[*node.Asset.MRN]) {
			nodes = append(nodes, node)
		}
	}

	return &lineage.LineageResponse{Nodes: nodes, Edges: edges, MoreLinks: resp.MoreLinks}
}

// declarerOf names the caller as the declarer of edges they add, so an edge added by hand or by a script reads as theirs.
func declarerOf(r *http.Request) string {
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		return principal.DisplayName()
	}
	return ""
}

// sending is the request's context with the caller as the sender of what it declares.
func sending(r *http.Request) context.Context {
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		return lineage.WithSender(r.Context(), runs.OwnerOf(principal))
	}
	return r.Context()
}

func isVisitor(r *http.Request) bool {
	p, _ := common.PrincipalFromContext(r.Context())
	return common.IsVisitor(p)
}
