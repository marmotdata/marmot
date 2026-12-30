package tasks_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestTheServiceRunsAsConfigured(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	cfg.Agents = config.AgentsConfig{
		Enabled: true, MaxConcurrentRuns: 3, RetentionDays: 30, TokensPerMonth: 5000000,
		Defaults: config.AgentLimitsConfig{MaxSteps: 1, MaxQueries: 2, MaxRows: 3, MaxTokens: 4, TimeoutSeconds: 5},
		Ceilings: config.AgentLimitsConfig{MaxSteps: 11, MaxQueries: 12, MaxRows: 13, MaxTokens: 14, TimeoutSeconds: 15},
	}
	assert.Equal(t, core.Config{
		Defaults:          core.Limits{MaxSteps: 1, MaxQueries: 2, MaxRows: 3, MaxTokens: 4, TimeoutSeconds: 5},
		Ceilings:          core.Limits{MaxSteps: 11, MaxQueries: 12, MaxRows: 13, MaxTokens: 14, TimeoutSeconds: 15},
		MaxConcurrentRuns: 3, RetentionDays: 30,
		Plan:    core.PlanLimits{TokensPerMonth: 5000000},
		Actions: core.ActionsConfig{WebhookBaseURL: "https://marmot.example.com"},
	}, tasksAPI.ServiceConfig(cfg))
}
