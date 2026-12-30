// Package consolepages names pages of the console that more than one part of the server links to, so a link in an MCP answer and one from the assistant lead to the same place.
package consolepages

import "net/url"

// Pipelines is the page that lists pipelines and their runs, with one pipeline's own page under it by its id. A build whose console has them elsewhere sets it from an init function: it is read without a lock once the server runs.
var Pipelines = "/runs"

// Pipeline is a pipeline's page, which takes the id of its schedule, or the list of pipelines when the id is unknown.
func Pipeline(scheduleID string) string {
	if scheduleID == "" {
		return Pipelines
	}
	return Pipelines + "/" + url.PathEscape(scheduleID)
}

// PipelineSettings is the page where a pipeline's settings are changed.
func PipelineSettings(scheduleID string) string {
	return "/pipelines/" + url.PathEscape(scheduleID) + "/edit"
}

// Integrations is the page where an administrator sets up the GitHub App.
const Integrations = "/settings/integrations"

// Agents is the page that lists agents.
const Agents = "/agents"

// Agent is an agent's page.
func Agent(id string) string { return Agents + "/" + url.PathEscape(id) }

// AgentRun is the page of one run of an agent.
func AgentRun(agentID, runID string) string { return Agent(agentID) + "/runs/" + url.PathEscape(runID) }
