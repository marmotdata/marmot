<script lang="ts">
	import { opensRow } from '#lib/agents/rowClick.ts';
	import type { MmPageChangeDetail } from '@marmotdata/elements/classes/pagination.js';
	import { m } from '#lib/paraglide/messages.js';
	import { resolve } from '$app/paths';
	import { excerptLine, outcomeBadge, runDuration, runTriggerLabel } from '#lib/agents/format.ts';
	import { dayHeading, runAt, timeOfDay } from '#lib/agents/rows.ts';
	import type { AgentRun } from '#lib/agents/api.ts';
	import OutcomeBadge from './OutcomeBadge.svelte';

	// One agent's runs, newest first as the server returns them: when, what each found and how it went, a page at a time. The list grows with the page and never scrolls inside itself.
	let {
		agentId,
		runs,
		total,
		pageNumber,
		pageSize,
		loading = false,
		error = '',
		onpage,
		onretry
	}: {
		agentId: string;
		runs: AgentRun[];
		total: number;
		pageNumber: number;
		pageSize: number;
		loading?: boolean;
		error?: string;
		onpage: (page: number) => void;
		onretry: () => void;
	} = $props();

	// What the run found, or why it ended without saying anything
	function line(run: AgentRun): string {
		const excerpt = excerptLine(run.excerpt);
		if (excerpt) return excerpt;
		if (run.status === 'failed') return run.error || outcomeBadge(run).detail;
		if (run.status === 'pending' && run.error) return run.error;
		return [runTriggerLabel(run.trigger), runDuration(run)].filter(Boolean).join(' · ');
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-3)">
	{#if error}
		<mm-callout tone="danger" compact heading={m.agents_error_runs()}>
			{error}
			<mm-button slot="actions" size="sm" onclick={onretry}>{m.common_retry()}</mm-button>
		</mm-callout>
	{:else if loading && runs.length === 0}
		<mm-skeleton count={3}></mm-skeleton>
	{:else if runs.length === 0}
		<mm-text variant="dense" tone="secondary">{m.agents_runs_empty()}</mm-text>
	{:else}
		<mm-list aria-label={m.agents_runs_title()}>
			{#each runs as run (run.id)}
				<mm-list-item href={resolve('/agents/[id]/runs/[runId]', { id: agentId, runId: run.id })}>
					<span slot="start" class="when">
						<span>{dayHeading(runAt(run))}</span>
						<span class="time">{timeOfDay(runAt(run))}</span>
					</span>
					{line(run)}
					<span slot="end" use:opensRow>
						<OutcomeBadge {run} />
					</span>
				</mm-list-item>
			{/each}
		</mm-list>
	{/if}

	{#if total > pageSize}
		<mm-pagination
			label={m.agents_runs_pagination_label()}
			page={pageNumber}
			page-size={pageSize}
			page-sizes=""
			{total}
			onmm-page-change={(e: CustomEvent<MmPageChangeDetail>) => onpage(e.detail.page)}
		></mm-pagination>
	{/if}
</div>

<style>
	.when {
		display: grid;
		min-inline-size: 6rem;
		font: var(--text-caption);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.time {
		color: var(--mm-text-2);
	}
</style>
