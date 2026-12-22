package tasks

import (
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/pkg/config"
)

// ServiceConfig is how the tasks service runs under cfg. What a run may propose and when the circuit breaker trips have no setting, so the service's own defaults apply. The number of tasks and the runs in a day are not capped here.
func ServiceConfig(cfg *config.Config) core.Config {
	limits := func(l config.AgentLimitsConfig) core.Limits {
		return core.Limits{MaxSteps: l.MaxSteps, MaxQueries: l.MaxQueries, MaxRows: l.MaxRows, MaxTokens: l.MaxTokens, TimeoutSeconds: l.TimeoutSeconds}
	}
	a := cfg.Agents
	return core.Config{
		Defaults:          limits(a.Defaults),
		Ceilings:          limits(a.Ceilings),
		MaxConcurrentRuns: a.MaxConcurrentRuns,
		RetentionDays:     a.RetentionDays,
		Plan:              core.PlanLimits{TokensPerMonth: a.TokensPerMonth},
		Actions:           core.ActionsConfig{WebhookBaseURL: cfg.Server.RootURL},
	}
}
