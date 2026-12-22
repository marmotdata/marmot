<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { draftFromAgent, type DraftBinding } from '#lib/agents/draft.ts';
	import { targetWords } from '#lib/agents/review.ts';
	import { approverNames, reversibilityWords, riskWords } from '#lib/agents/tools.ts';
	import type { Agent } from '#lib/agents/api.ts';
	import AgentLogos from './AgentLogos.svelte';
	import SwitchOnNote from './SwitchOnNote.svelte';

	// The tools an agent may use as it was saved: what it reads, then the changes it may propose with what each risks, whether it can be undone and who approves it. A tool that is switched off for its pipeline says so.
	let { agent }: { agent: Agent } = $props();

	let bindings = $derived(draftFromAgent(agent).actions);
	let reads = $derived(bindings.filter((b) => b.risk === 0));
	let writes = $derived(bindings.filter((b) => b.risk > 0));
	let needs = $derived(agent.needs_switching_on ?? []);

	function isOff(b: DraftBinding): boolean {
		return needs.some((n) => n.kind === 'tool' && n.pipeline === b.source && n.name === b.action);
	}

	function approval(b: DraftBinding): string {
		const names = approverNames(b.approvers);
		if (b.approvals === 0) return m.agents_no_approval_needed();
		const count = m.agents_approvals_count({
			count: b.approvals,
			formatted: formatNumber(b.approvals)
		});
		return m.agents_tool_approval({ count, names: names || m.agents_approvers_default() });
	}

	function detail(b: DraftBinding): string {
		const parts = [b.source];
		const target = targetWords(b);
		if (target) parts.push(m.agents_steps_limited({ values: target }));
		if (b.risk > 0) parts.push(riskWords(b.risk), reversibilityWords(b.reversibility), approval(b));
		return parts.filter(Boolean).join(' · ');
	}
</script>

{#snippet list(items: DraftBinding[], label: string)}
	<mm-list aria-label={label}>
		{#each items as binding (`${binding.source}/${binding.action}`)}
			<mm-list-item secondary={detail(binding)}>
				<span slot="start"><AgentLogos providers={[binding.plugin ?? '']} align={false} /></span>
				{binding.title || binding.action}
				{#if isOff(binding)}<mm-tag slot="end">{m.agents_switched_off()}</mm-tag>{/if}
			</mm-list-item>
		{/each}
	</mm-list>
{/snippet}

<SwitchOnNote {needs} saved />

{#if agent.actions_paused}
	<mm-callout tone="warning" compact heading={m.agents_actions_paused_heading()}>
		{agent.actions_paused_reason ?? ''}
	</mm-callout>
{/if}

<mm-section level={2} heading={m.agents_tools_reads()}>
	<div class="mm-stack" style="--mm-gap: var(--space-3)">
		<mm-text variant="dense" tone="secondary" block>
			{agent.sources?.length
				? m.agents_tools_marmot_sources({ sources: agent.sources.join(', ') })
				: m.agents_tools_marmot()}
		</mm-text>
		{#if reads.length}{@render list(reads, m.agents_tools_reads())}{/if}
	</div>
</mm-section>

<mm-section level={2} heading={m.agents_tools_writes()}>
	{#if writes.length}
		{@render list(writes, m.agents_tools_writes())}
	{:else}
		<mm-text variant="dense" tone="secondary" block>{m.agents_tools_no_writes()}</mm-text>
	{/if}
</mm-section>
