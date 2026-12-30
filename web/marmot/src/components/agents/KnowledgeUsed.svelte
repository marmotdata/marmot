<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import type { KnowledgeUsed } from '#lib/agents/api.ts';

	// Which of the organisation's written definitions an answer rests on, each linking to its entry, so a reader can check the rule as well as the numbers. Only entries the run read in full are listed.
	let { entries, compact = false }: { entries: KnowledgeUsed[]; compact?: boolean } = $props();
</script>

{#if entries.length}
	<span class="used" class:compact>
		<mm-icon name="article" size={16} aria-hidden="true"></mm-icon>
		<span class="label">{m.agents_rests_on()}</span>
		{#each entries as entry, index (entry.mrn)}
			{#if index > 0}<span aria-hidden="true">·</span>{/if}
			{#if compact}
				<span>{entry.title}</span>
			{:else}
				<mm-link href={resolve('/knowledge/[id]', { id: entry.id })}>{entry.title}</mm-link>
			{/if}
		{/each}
	</span>
{/if}

<style>
	.used {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-2);
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	.compact {
		font: var(--text-caption);
	}
	.label {
		color: var(--mm-text-2);
	}
</style>
