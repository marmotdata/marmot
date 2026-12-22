<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { runAsName, triggerSummary } from '#lib/agents/format.ts';
	import { modelLabel, type AgentModels } from '#lib/agents/models.ts';
	import type { Agent } from '#lib/agents/api.ts';

	// What an agent is set up as, under its instructions: when it runs, who answers for it, who it acts as, the model it runs on and who is told about each run.
	let { agent, models }: { agent: Agent; models: AgentModels } = $props();

	// An agent usually runs as its owner, whose name is then already known
	let owner = $derived(
		agent.owner_name ||
			(agent.run_as?.type === 'user' && agent.run_as.id === agent.owner_user_id
				? agent.run_as.name
				: '')
	);
</script>

<mm-description-list>
	<mm-description term={m.agents_sum_term_starts()}>{triggerSummary(agent.trigger)}</mm-description>
	{#if owner}
		<mm-description term={m.agents_fact_owner()}>{owner}</mm-description>
	{/if}
	{#if runAsName(agent.run_as)}
		<mm-description term={m.agents_fact_runs_as()}>{runAsName(agent.run_as)}</mm-description>
	{/if}
	<mm-description term={m.agents_model_label()}>
		{modelLabel(models, agent.model_connection_id, agent.model)}
	</mm-description>
	<mm-description term={m.agents_reports_label()}>
		{agent.reports_to
			? agent.reports_to.name || agent.reports_to.id
			: owner || m.agents_reports_owner()}
	</mm-description>
</mm-description-list>
