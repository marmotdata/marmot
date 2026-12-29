<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { draftFromAgent, type DraftBinding } from '#lib/agents/draft.ts';
	import { reportsToName, triggerSummary } from '#lib/agents/format.ts';
	import { limitsInWords } from '#lib/agents/limits.ts';
	import { modelOfMonth, spentWords } from '#lib/agents/month.ts';
	import { modelLabel, type AgentModels } from '#lib/agents/models.ts';
	import { accessWords, ownerName } from '#lib/agents/ownership.ts';
	import { bySource, readLabel, targetWords } from '#lib/agents/review.ts';
	import { approverNames } from '#lib/agents/tools.ts';
	import { undoWords } from '#lib/changes/view.ts';
	import { costWords } from '#lib/models/usage.ts';
	import type { Agent } from '#lib/agents/api.ts';
	import ShowMore from './ShowMore.svelte';

	// What an agent does, as it was saved: its instructions, when it runs, what it reads, whose access it uses and every change it may make with who approves it. Who hears about it and its model are said only where somebody chose them.
	let { agent, models }: { agent: Agent; models: AgentModels } = $props();

	let byModel = $state(false);
	let spent = $derived(spentWords(agent));

	// Long instructions start clamped to three lines; the button only appears when the clamp hides something
	let open = $state(false);
	let text = $state<HTMLElement | null>(null);
	let long = $state(false);
	$effect(() => {
		void agent.prompt;
		const el = text;
		if (!el || open) return;
		// Measured again as fonts load and the page narrows
		const observer = new ResizeObserver(() => (long = el.scrollHeight > el.clientHeight + 1));
		observer.observe(el);
		return () => observer.disconnect();
	});

	let bindings = $derived(draftFromAgent(agent).actions);
	let reads = $derived(bySource(bindings.filter((b) => b.risk === 0)));
	let writes = $derived(bindings.filter((b) => b.risk > 0));
	let limits = $derived(limitsInWords(agent.limits));
	let owner = $derived(ownerName(agent));
	// Usually the agent uses its owner's access, and then one line says both
	let ownerDiffers = $derived(
		!!owner && !(agent.run_as?.type === agent.owner?.type && agent.run_as?.id === agent.owner?.id)
	);

	function isOff(b: DraftBinding): boolean {
		return (agent.needs_switching_on ?? []).some(
			(n) => n.kind === 'tool' && n.pipeline === b.source && n.name === b.action
		);
	}

	function named(b: DraftBinding, label: string): string {
		return isOff(b) ? `${label} (${m.agents_switched_off()})` : label;
	}

	function approval(b: DraftBinding): string {
		if (b.approvals === 0) return m.agents_no_approval_needed();
		return m.agents_tool_approval({
			count: m.agents_approvals_count({
				count: b.approvals,
				formatted: formatNumber(b.approvals)
			}),
			names: approverNames(b.approvers) || m.agents_approvers_default()
		});
	}

	function detail(b: DraftBinding): string {
		const target = targetWords(b);
		return [
			b.source,
			target && m.agents_steps_limited({ values: target }),
			approval(b),
			undoWords(b.reversibility)
		]
			.filter(Boolean)
			.join(' · ');
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-5)">
	<div class="asked">
		<p class="prompt" class:clamped={!open} bind:this={text}>{agent.prompt}</p>
		{#if long || open}
			<ShowMore
				label={open ? m.agents_show_less() : m.agents_show_whole()}
				expanded={open}
				onclick={() => (open = !open)}
			/>
		{/if}
	</div>

	<mm-description-list>
		<mm-description term={m.agents_sum_term_starts()}>
			{triggerSummary(agent.trigger)}
		</mm-description>
		<mm-description term={m.agents_fact_access()}>{accessWords(agent)}</mm-description>
		{#if ownerDiffers}
			<mm-description term={m.agents_fact_owner()}>{owner}</mm-description>
		{/if}
		<mm-description term={m.agents_steps_looks()}>
			{agent.sources?.length
				? m.agents_tools_marmot_sources({ sources: agent.sources.join(', ') })
				: m.agents_tools_marmot()}
			{#each reads as group (group.source)}
				<span class="source">
					{group.source}: {group.items.map((b) => named(b, readLabel(b))).join(', ')}
				</span>
			{/each}
		</mm-description>
		{#if agent.reports_to}
			<mm-description term={m.agents_reports_label()}>
				{reportsToName(agent.reports_to)}
			</mm-description>
		{/if}
		{#if agent.model_connection_id}
			<mm-description term={m.agents_model_label()}>
				{modelLabel(models, agent.model_connection_id, agent.model)}
			</mm-description>
		{/if}
		{#if spent}
			<mm-description term={m.agents_month_label()}>
				{spent}
				{#if agent.month?.models.length}
					<ShowMore
						label={m.agents_month_by_model()}
						expanded={byModel}
						onclick={() => (byModel = !byModel)}
					/>
				{/if}
				{#if byModel}
					{#each agent.month?.models ?? [] as used (`${used.slot}/${used.connection_id}`)}
						<span class="source">
							{[modelOfMonth(used), costWords(used, true)].filter(Boolean).join(': ')}
						</span>
					{/each}
				{/if}
			</mm-description>
		{/if}
		{#if limits.length}
			<mm-description term={m.agents_fact_limits()}>{limits.join(' · ')}</mm-description>
		{/if}
		{#if !writes.length}
			<mm-description term={m.agents_steps_may()}>{m.agents_steps_nothing()}</mm-description>
		{/if}
	</mm-description-list>

	{#if writes.length}
		<div class="writes">
			<h3 class="mm-label" id="agent-may-change">{m.agents_steps_may()}</h3>
			<mm-list aria-labelledby="agent-may-change">
				{#each writes as binding (`${binding.source}/${binding.action}`)}
					<mm-list-item secondary={detail(binding)}>
						{named(binding, binding.title || binding.action)}
					</mm-list-item>
				{/each}
			</mm-list>
		</div>
	{/if}
</div>

<style>
	.asked,
	.writes {
		display: grid;
		gap: var(--space-1);
	}
	.asked {
		justify-items: start;
	}
	.writes h3 {
		margin: 0;
	}
	.prompt {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		max-width: 75ch;
	}
	.clamped {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		overflow: hidden;
	}
	.source {
		display: block;
		overflow-wrap: anywhere;
	}
</style>
