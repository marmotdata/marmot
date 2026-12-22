<script lang="ts">
	import { opensRow } from '#lib/agents/rowClick.ts';
	import { resolve } from '$app/paths';
	import {
		foundLine,
		formatStamp,
		nextLine,
		runAt,
		agentPill,
		agentProviders
	} from '#lib/agents/rows.ts';
	import type { Agent } from '#lib/agents/api.ts';
	import type { Asset } from '#lib/assets/types.ts';
	import { assetHref, providerKey } from '#components/asset/assetFormat.ts';
	import { m } from '#lib/paraglide/messages.js';
	import OutcomeBadge from './OutcomeBadge.svelte';
	import AgentLogos from './AgentLogos.svelte';

	// One row per agent: the plugins it uses, its name with what its last run found under it, and at the end how that run went and when it runs next. The whole row opens the agent. An agent that runs elsewhere and reports to Marmot follows them, with the asset the catalog holds for it to open. A badge says which is which.
	let {
		agents,
		observed = [],
		label,
		steps = {}
	}: {
		agents: Agent[];
		/** Agents that run elsewhere, as the catalog holds them. */
		observed?: Asset[];
		label: string;
		/** The step each running agent is on, by agent id. */
		steps?: Record<string, string>;
	} = $props();
</script>

<mm-list aria-label={label}>
	{#each agents as agent (agent.id)}
		{@const pill = agentPill(agent)}
		{@const next = nextLine(agent)}
		<mm-list-item
			href={resolve('/agents/[id]', { id: agent.id })}
			secondary={foundLine(agent, steps[agent.id])}
		>
			<span slot="start"><AgentLogos providers={agentProviders(agent)} /></span>
			<span class="name">{agent.name}<mm-tag>{m.agents_badge_marmot()}</mm-tag></span>
			<span slot="end" class="meta" use:opensRow>
				<span class="last">
					{#if pill}
						<OutcomeBadge {pill} />
					{/if}
					{#if agent.last_run}
						<span>{formatStamp(runAt(agent.last_run))}</span>
					{/if}
				</span>
				{#if next}
					<span>{next}</span>
				{/if}
			</span>
		</mm-list-item>
	{/each}
	{#each observed as asset (asset.id)}
		<mm-list-item
			href={assetHref(asset)}
			secondary={asset.user_description || asset.description || m.agents_observed_line()}
		>
			<span slot="start"><AgentLogos providers={[providerKey(asset)]} /></span>
			<span class="name">{asset.name}<mm-tag>{m.agents_badge_observed()}</mm-tag></span>
			{#if asset.last_sync_at}
				<span slot="end" class="meta" use:opensRow>
					{m.agents_observed_seen({ when: formatStamp(asset.last_sync_at) })}
				</span>
			{/if}
		</mm-list-item>
	{/each}
</mm-list>

<style>
	.meta {
		display: grid;
		gap: var(--space-1);
		justify-items: end;
		color: var(--mm-text-2);
		font: var(--text-caption);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.name {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.last {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
	}
	/* What starts it next can be a sentence, which would leave the name no room */
	@media (max-width: 40rem) {
		.meta {
			max-width: 8rem;
			text-align: end;
			white-space: normal;
		}
		.last {
			flex-wrap: wrap;
			justify-content: flex-end;
		}
	}
</style>
