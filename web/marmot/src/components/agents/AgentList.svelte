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
	import { MediaQuery } from 'svelte/reactivity';
	import OutcomeBadge from './OutcomeBadge.svelte';
	import AgentLogos from './AgentLogos.svelte';

	// One row per agent: the plugins it uses, its name with what its last run found under it, and at the end how that run went and when it runs next. The whole row opens the agent. An agent that runs elsewhere and reports to Marmot follows them, with the asset the catalog holds for it to open. A badge marks those.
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

	// On a phone how the last run went stands under what it found instead of beside it, so the words have the whole width
	const phone = new MediaQuery('max-width: 40rem', false);
	let metaSlot = $derived(phone.current ? 'secondary' : 'end');
</script>

<mm-list aria-label={label}>
	{#each agents as agent (agent.id)}
		{@const pill = agentPill(agent)}
		{@const next = nextLine(agent)}
		<mm-list-item href={resolve('/agents/[id]', { id: agent.id })}>
			<span slot="secondary" class="found">{foundLine(agent, steps[agent.id])}</span>
			<span slot="start"><AgentLogos providers={agentProviders(agent)} /></span>
			{agent.name}
			<span slot={metaSlot} class="meta" use:opensRow>
				{#if pill || agent.last_run}
					<span class="last">
						{#if pill}
							<OutcomeBadge {pill} />
						{/if}
						{#if agent.last_run}
							<span>{formatStamp(runAt(agent.last_run))}</span>
						{/if}
					</span>
				{/if}
				{#if next}
					<span>{next}</span>
				{/if}
			</span>
		</mm-list-item>
	{/each}
	{#each observed as asset (asset.id)}
		<mm-list-item href={assetHref(asset)}>
			<span slot="secondary" class="found">
				{asset.user_description || asset.description || m.agents_observed_line()}
			</span>
			<span slot="start"><AgentLogos providers={[providerKey(asset)]} /></span>
			<span class="name">{asset.name}<mm-tag>{m.agents_badge_observed()}</mm-tag></span>
			{#if asset.last_sync_at}
				<span slot={metaSlot} class="meta" use:opensRow>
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
	.found {
		display: block;
	}
	@media (max-width: 40rem) {
		.found {
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
			overflow: hidden;
		}
		.meta {
			display: flex;
			flex-wrap: wrap;
			gap: 0 var(--space-3);
			margin-block-start: var(--space-1);
			white-space: normal;
		}
	}
</style>
