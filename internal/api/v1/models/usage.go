package models

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelusage"
)

// maxUsageAgents is how many agents a month's usage names. The rest are added up with the others.
const maxUsageAgents = 200

// ConnectionUsage is what one connection was used for.
type ConnectionUsage struct {
	// ConnectionID is empty for tests of settings that were not saved yet.
	ConnectionID string `json:"connection_id"`
	Name         string `json:"name"`
	// Location is where the model runs, and where it ran at its last call when it is no longer connected.
	Location modelconn.Location `json:"location,omitempty" swaggertype:"string" enums:"local,private,external"`
	// Connected is false for a model that was removed since.
	Connected bool `json:"connected"`
	modelusage.Total
} // @name ModelConnectionUsage

// UseUsage is what models were used for one kind of work.
type UseUsage struct {
	Use string `json:"use" enums:"chat,agent,draft,test"`
	modelusage.Total
} // @name ModelUseUsage

// AgentUsage is what one agent used.
type AgentUsage struct {
	TaskID string `json:"task_id"`
	Name   string `json:"name"`
	modelusage.Total
} // @name ModelAgentUsage

// UsageResponse is what models used and cost in a month.
type UsageResponse struct {
	// Month is the calendar month in UTC, such as 2026-12.
	Month       string            `json:"month"`
	Total       modelusage.Total  `json:"total"`
	Connections []ConnectionUsage `json:"connections"`
	Uses        []UseUsage        `json:"uses"`
	Agents      []AgentUsage      `json:"agents"`
	// OtherAgents adds up the agents the caller may not read, those deleted since and any beyond the 200 that used the most. It is left out when there are none.
	OtherAgents *modelusage.Total `json:"other_agents,omitempty"`
} // @name ModelUsageResponse

// add counts b with a. What is not known of either is not known of both.
func add(a, b modelusage.Total) modelusage.Total {
	out := modelusage.Total{
		Calls: a.Calls + b.Calls, InputTokens: a.InputTokens + b.InputTokens, OutputTokens: a.OutputTokens + b.OutputTokens,
		CacheReadTokens: a.CacheReadTokens + b.CacheReadTokens, CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
		CostUSD: a.CostUSD, UnpricedTokens: a.UnpricedTokens + b.UnpricedTokens, CostStatus: a.CostStatus,
	}
	if b.CostUSD != nil {
		sum := *b.CostUSD
		if a.CostUSD != nil {
			sum += *a.CostUSD
		}
		out.CostUSD = &sum
	}
	for _, s := range []string{modelusage.StatusUnknown, modelusage.StatusEstimated, modelusage.StatusActual} {
		if a.CostStatus == s || b.CostStatus == s {
			out.CostStatus = s
			break
		}
	}
	return out
}

// mostFirst orders usage by its cost, then by its tokens.
func mostFirst(a, b modelusage.Total) int {
	cost := func(t modelusage.Total) float64 {
		if t.CostUSD == nil {
			return 0
		}
		return *t.CostUSD
	}
	return cmp.Or(cmp.Compare(cost(b), cost(a)), cmp.Compare(b.InputTokens+b.OutputTokens, a.InputTokens+a.OutputTokens))
}

// usage adds up a month
// @Summary Get what models used and cost
// @Description Get the calls, tokens and cost of a calendar month in UTC, for each model, for each kind of work and for each agent whose results the caller may read. The other agents are one line. A cost is worked out when a call is made and does not change with later prices. Usage is kept for 24 months.
// @Tags models
// @Produce json
// @Param month query string false "Month as YYYY-MM; the current one when left out"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} UsageResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getModelUsage
// @Router /api/v1/models/usage [get]
func (h *Handler) usage(w http.ResponseWriter, r *http.Request) {
	month := modelusage.Month(time.Now())
	if given := r.URL.Query().Get("month"); given != "" {
		var err error
		if month, err = time.Parse("2006-01", given); err != nil {
			common.RespondError(w, http.StatusBadRequest, "Give the month as YYYY-MM, such as 2026-12")
			return
		}
	}
	viewer, _ := common.PrincipalFromContext(r.Context())
	out, err := h.monthUsage(r.Context(), viewer, month)
	if err != nil {
		respondServiceError(w, err, "add up what models used")
		return
	}
	common.RespondJSON(w, http.StatusOK, out)
}

func (h *Handler) monthUsage(ctx context.Context, viewer auth.Principal, month time.Time) (*UsageResponse, error) {
	ledger, f := h.service.Usage(), modelusage.Filter{Month: month}
	out := &UsageResponse{Month: month.Format("2006-01"), Connections: []ConnectionUsage{}, Uses: []UseUsage{}, Agents: []AgentUsage{}}

	uses, err := ledger.TotalsBy(ctx, modelusage.ByUse, f)
	if err != nil {
		return nil, err
	}
	for use, t := range uses {
		out.Uses = append(out.Uses, UseUsage{Use: use, Total: t})
		out.Total = add(out.Total, t)
	}
	slices.SortFunc(out.Uses, func(a, b UseUsage) int {
		return cmp.Or(mostFirst(a.Total, b.Total), cmp.Compare(a.Use, b.Use))
	})

	if err := h.connectionUsage(ctx, out, f); err != nil {
		return nil, err
	}
	return out, h.agentUsage(ctx, viewer, out, f)
}

func (h *Handler) connectionUsage(ctx context.Context, out *UsageResponse, f modelusage.Filter) error {
	slots, err := h.service.Usage().Models(ctx, f)
	if err != nil {
		return err
	}
	connected, err := h.service.List(ctx)
	if err != nil {
		return err
	}
	at := map[string]int{}
	for _, m := range slots {
		i, seen := at[m.ConnectionID]
		if !seen {
			i = len(out.Connections)
			at[m.ConnectionID] = i
			c := ConnectionUsage{ConnectionID: m.ConnectionID, Name: m.Name, Location: modelconn.Location(m.Location)}
			if n := slices.IndexFunc(connected, func(c modelconn.Connection) bool { return c.ID == m.ConnectionID }); n >= 0 {
				c.Name, c.Location, c.Connected = connected[n].Name, connected[n].Location, true
			}
			if m.ConnectionID == "" {
				// Each test before saving had settings of its own, so no one name or place is right for all
				c.Name, c.Location = "", ""
			}
			out.Connections = append(out.Connections, c)
		}
		out.Connections[i].Total = add(out.Connections[i].Total, m.Total)
	}
	slices.SortFunc(out.Connections, func(a, b ConnectionUsage) int {
		return cmp.Or(mostFirst(a.Total, b.Total), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ConnectionID, b.ConnectionID))
	})
	return nil
}

func (h *Handler) agentUsage(ctx context.Context, viewer auth.Principal, out *UsageResponse, f modelusage.Filter) error {
	totals, err := h.service.Usage().TotalsBy(ctx, modelusage.ByAgent, f)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(totals))
	for id := range totals {
		ids = append(ids, id)
	}
	names := map[string]string{}
	if h.agents != nil && len(ids) > 0 {
		if names, err = h.agents.ReadableNames(ctx, viewer, ids); err != nil {
			return err
		}
	}
	other := func(t modelusage.Total) {
		if out.OtherAgents == nil {
			out.OtherAgents = &modelusage.Total{}
		}
		*out.OtherAgents = add(*out.OtherAgents, t)
	}
	for id, t := range totals {
		if name, may := names[id]; may {
			out.Agents = append(out.Agents, AgentUsage{TaskID: id, Name: name, Total: t})
		} else {
			other(t)
		}
	}
	slices.SortFunc(out.Agents, func(a, b AgentUsage) int {
		return cmp.Or(mostFirst(a.Total, b.Total), cmp.Compare(a.Name, b.Name), cmp.Compare(a.TaskID, b.TaskID))
	})
	if len(out.Agents) > maxUsageAgents {
		for _, a := range out.Agents[maxUsageAgents:] {
			other(a.Total)
		}
		out.Agents = out.Agents[:maxUsageAgents]
	}
	return nil
}
