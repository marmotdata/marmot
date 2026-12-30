<script lang="ts">
	import { outcomeBadge } from '#lib/agents/format.ts';
	import { runPill, type RowPill } from '#lib/agents/rows.ts';
	import type { AgentRun } from '#lib/agents/api.ts';

	// How a run or agent went as one pill: Done, Partly done, Failed, Running (live) or Paused. Given a run, it can add why the run failed when it ended without an answer.
	let {
		run,
		pill,
		detail = false
	}: {
		run?: Pick<AgentRun, 'status' | 'outcome' | 'error_code' | 'waits_for_approval'>;
		pill?: RowPill;
		detail?: boolean;
	} = $props();

	let shown = $derived(pill ?? (run ? runPill(run) : null));
	let why = $derived(detail && run ? outcomeBadge(run).detail : '');
</script>

{#if shown}
	<span class="badge">
		{#if shown.status}
			<mm-status-pill status={shown.status}>{shown.label}</mm-status-pill>
		{:else}
			<mm-status-pill state={shown.state} live={shown.live}>{shown.label}</mm-status-pill>
		{/if}
		{#if why}
			<mm-text variant="dense" tone="secondary">{why}</mm-text>
		{/if}
	</span>
{/if}

<style>
	.badge {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
		flex-wrap: wrap;
	}
</style>
