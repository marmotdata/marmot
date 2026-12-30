<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { dayAt } from '#lib/agents/times.ts';
	import type { Agent, AgentRun } from '#lib/agents/api.ts';
	import { Room } from '#lib/mm/room.svelte.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import OutcomeBadge from './OutcomeBadge.svelte';
	import RunResult from './RunResult.svelte';

	// What the agent last came up with, so nobody has to open its history to find out. Readers get the whole result; everyone else gets how the last run ended.
	let { agent }: { agent: Agent } = $props();

	let canRead = $derived(agent.can.read_results.allowed);

	let latest = $derived(canRead ? agent.latest_result : undefined);
	let lastRun = $derived(agent.last_run);
	// A run after the latest result that ended without one, such as a timeout, is worth a line of its own
	let laterRun = $derived(lastRun && latest && lastRun.id !== latest.id ? lastRun : undefined);
	// The run the head speaks for: the one with the result, or else the last one
	let shown = $derived(latest?.result ? latest : lastRun);

	// The head has no room for both beside the heading, so they stand above the answer
	const narrow = new Room(640, 720);

	function runLink(run: AgentRun): string {
		return resolve('/agents/[id]/runs/[runId]', { id: agent.id, runId: run.id });
	}

	function when(run: AgentRun): string {
		return dayAt(run.finished_at || run.started_at || run.created_at);
	}
</script>

<!-- The answer gets its own box, with its outcome and time in the head, so it never blends into the prompt above it -->
<mm-panel
	heading={m.agents_latest_heading()}
	icon="article"
	padding="default"
	link-href={shown ? runLink(shown) : undefined}
	link-label={shown ? m.agents_open_run() : undefined}
>
	{#if shown && narrow.current}
		<p class="head above">{@render outcome(shown)}</p>
	{:else if shown}
		<span slot="actions" class="head">{@render outcome(shown)}</span>
	{/if}
	{#if latest?.result}
		<RunResult result={latest.result} preview tablesOpen={false} />
	{:else if lastRun}
		{#if canRead}
			<mm-text variant="dense" tone="secondary" block>{m.agents_latest_none()}</mm-text>
		{:else}
			<NoAccess compact thing={m.agents_no_read_thing()} reason={agent.can.read_results.reason} />
		{/if}
	{:else}
		<mm-text variant="dense" tone="secondary" block>{m.agents_runs_empty()}</mm-text>
	{/if}

	{#if laterRun}
		<p slot="footer" class="later">
			<mm-text variant="dense" tone="secondary">
				{m.agents_later_run({ time: when(laterRun) })}
			</mm-text>
			<OutcomeBadge run={laterRun} detail />
			<mm-link muted href={runLink(laterRun)}>{m.agents_open_run()}</mm-link>
		</p>
	{/if}
</mm-panel>

{#snippet outcome(run: AgentRun)}
	<OutcomeBadge {run} detail={!latest?.result} />
	<mm-text variant="dense" tone="secondary">
		{m.agents_ran_at({ time: when(run) })}
	</mm-text>
{/snippet}

<style>
	.head,
	.later {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-3);
		margin: 0;
	}
	.above {
		margin-block-end: var(--space-3);
	}
</style>
