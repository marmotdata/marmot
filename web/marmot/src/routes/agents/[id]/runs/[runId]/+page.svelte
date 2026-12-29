<script lang="ts">
	import { costWords } from '#lib/agents/cost.ts';
	import { runOnPast } from '#lib/agents/trigger.ts';
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot, onAccessChange } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		cancelAgentRun,
		getAgentRun,
		isAgentsNotEnabled,
		listProposals
	} from '#lib/agents/api.ts';
	import { isActive, runDuration } from '#lib/agents/format.ts';
	import { dayAt, runPill } from '#lib/agents/rows.ts';
	import type { RunStep, AgentProposal, AgentRun } from '#lib/agents/api.ts';
	import OutcomeBadge from '#components/agents/OutcomeBadge.svelte';
	import RunResult from '#components/agents/RunResult.svelte';
	import RunSteps from '#components/agents/RunSteps.svelte';
	import RunStart from '#components/agents/RunStart.svelte';
	import { byUrgency, proposalItem } from '#lib/agents/waiting.ts';
	import WaitingChanges from '#components/changes/WaitingChanges.svelte';
	import ChangesMade from '#components/agents/ChangesMade.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import AskMarmot from '#components/agents/AskMarmot.svelte';
	import { actorName } from '#lib/changes/view.ts';

	const POLL_MS = 2000;
	// Somebody else may decide a change this run asked for while the page is open
	const WAITING_POLL_MS = 30_000;

	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));
	let agentId = $derived(page.params.id ?? '');
	let runId = $derived(page.params.runId ?? '');
	let run = $state<AgentRun | null>(null);
	let steps = $state<RunStep[]>([]);
	// Results and the step record can contain data, so the server only sends them to readers
	let canRead = $derived(run?.can?.read_result.allowed ?? !!run?.result);
	let notEnabled = $state(false);
	let loadError = $state('');
	let cancelling = $state(false);
	let pollTimer: ReturnType<typeof setTimeout> | undefined;
	let waitingTimer: ReturnType<typeof setTimeout> | undefined;
	let changesSeen = $state(0);
	let gone = false;

	// The end of the stream, and whether it is on screen: new steps only scroll the page when the reader is already at the bottom
	let end = $state<HTMLElement | null>(null);
	let atEnd = true;

	let active = $derived(isActive(run?.status));
	// Long runs show their first and last steps until someone asks for the rest; a run still going shows them all
	let stepsOpen = $state(false);
	let stepsShown = $state(false);
	let waiting = $state<AgentProposal[]>([]);
	let needs = $derived(byUrgency(waiting.map((p) => proposalItem(p, 'run'))));
	let agentName = $derived(run?.task_name || m.agents_fallback_name());
	let agentHref = $derived(resolve('/agents/[id]', { id: run?.task_id || agentId }));
	let title = $derived(
		run ? m.agents_run_title({ when: dayAt(run.started_at || run.created_at) }) : ''
	);
	let facts = $derived.by(() => {
		if (!run) return '';
		const parts: string[] = [];
		const duration = runDuration(run);
		if (duration)
			parts.push(active ? m.agents_running_for({ duration }) : m.agents_took({ duration }));
		else if (run.status === 'pending') parts.push(m.agents_not_started());
		parts.push(startedBy(run));
		const model = run.model_connection_name || run.model;
		if (model) parts.push(m.agents_run_on_model({ model }));
		const cost = costWords(run.usage?.estimated_cost_usd);
		if (cost) parts.push(cost);
		return parts.join(' · ');
	});

	function startedBy(r: AgentRun): string {
		switch (r.trigger) {
			case 'schedule':
				return m.agents_started_by_schedule();
			case 'manual':
				return r.requested_by
					? m.agents_started_by_person({ name: actorName(r.requested_by) })
					: m.agents_started_by_hand();
			case 'alert':
				return m.agents_started_by_alert();
			case 'event':
				return m.agents_started_by_event();
			case 'once':
				return m.agents_started_at_set_time();
			default:
				return '';
		}
	}

	// The changes this run proposed that wait for approval; a running run may propose more, so it looks again as steps arrive
	async function loadWaiting(agent: string, id: string) {
		try {
			const list = await listProposals({
				agentId: agent,
				runId: id,
				status: ['pending', 'approving'],
				limit: 50
			});
			if (id !== runId || gone) return;
			waiting = list.proposals;
			changesSeen++;
		} catch {
			// What was read last stays, and it looks again
			if (id !== runId || gone) return;
		}
		clearTimeout(waitingTimer);
		if (waiting.length) waitingTimer = setTimeout(() => loadWaiting(agent, id), WAITING_POLL_MS);
	}

	// Steps arrive in order and never change once written, so a poll only adds the ones not seen yet
	function merge(incoming: RunStep[] | undefined) {
		if (!incoming?.length) return;
		const seen = new Set(steps.map((step) => step.seq));
		const fresh = incoming.filter((step) => !seen.has(step.seq));
		if (fresh.length === 0) return;
		steps = [...steps, ...fresh].sort((a, b) => a.seq - b.seq);
	}

	async function load(id: string) {
		clearTimeout(pollTimer);
		try {
			const loaded = await getAgentRun(id);
			if (id !== runId) return;
			const follow = atEnd && run !== null && isActive(loaded.status);
			const before = steps.length;
			run = loaded;
			merge(loaded.steps);
			if (steps.length !== before || before === 0) loadWaiting(loaded.task_id, id);
			loadError = '';
			if (follow) {
				await tick();
				end?.scrollIntoView({ block: 'end', behavior: 'smooth' });
			}
			if (isActive(loaded.status)) pollTimer = setTimeout(() => load(id), POLL_MS);
		} catch (err) {
			if (id !== runId) return;
			if (isAgentsNotEnabled(err)) notEnabled = true;
			else if (run) pollTimer = setTimeout(() => load(id), POLL_MS * 3);
			else loadError = err instanceof Error ? err.message : m.agents_error_run_load();
		}
	}

	$effect(() => {
		const id = runId;
		clearTimeout(waitingTimer);
		run = null;
		steps = [];
		waiting = [];
		stepsOpen = false;
		stepsShown = false;
		loadError = '';
		notEnabled = false;
		untrack(() => load(id));
	});
	onAccessChange(() => {
		if (!run) load(runId);
	});

	$effect(() => {
		setCrumbs([
			{ label: m.agents_heading(), href: resolve('/agents') },
			{ label: agentName, href: agentHref },
			{ label: m.agents_run() }
		]);
	});

	let observer: IntersectionObserver | undefined;
	onMount(() => {
		observer = new IntersectionObserver((entries) => {
			atEnd = entries.some((entry) => entry.isIntersecting);
		});
	});
	$effect(() => {
		if (!end || !observer) return;
		observer.observe(end);
		return () => observer?.unobserve(end as HTMLElement);
	});

	onDestroy(() => {
		gone = true;
		clearTimeout(pollTimer);
		clearTimeout(waitingTimer);
		observer?.disconnect();
	});

	async function cancel() {
		if (!run) return;
		cancelling = true;
		try {
			const updated = await cancelAgentRun(run.id);
			toasts.success(m.agents_cancel_requested_toast());
			if (updated?.id) run = { ...run, ...updated, steps: run.steps };
			await load(run.id);
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.agents_error_cancel());
		} finally {
			cancelling = false;
		}
	}
</script>

{#snippet changes(r: AgentRun)}
	<ChangesMade agentId={r.task_id} runId={r.id} version={changesSeen} expected={false} />
{/snippet}

<svelte:head>
	<title>{m.agents_run_page_title({ name: agentName })}</title>
</svelte:head>

{#if ($myAccess.checked && !canView) || notEnabled}
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<mm-page-header heading={m.agents_heading()}></mm-page-header>
		<AgentsUnavailable reason={$myAccess.checked && !canView ? 'no-access' : 'not-enabled'} />
	</div>
{:else if loadError}
	<mm-callout tone="danger" heading={m.agents_error_run_load()}>
		{loadError}
		<mm-button slot="actions" size="sm" href={agentHref}>{m.agents_back_to_agent()}</mm-button>
	</mm-callout>
{:else if !run}
	<mm-skeleton loading count={6}></mm-skeleton>
{:else}
	<div class="run">
		<mm-page-header heading={title}>
			<span slot="description" class="facts">
				<OutcomeBadge pill={runPill(run)} />
				<span>{facts}</span>
			</span>
			{#if active}
				<mm-button
					slot="actions"
					icon="stop"
					loading={cancelling}
					disabled={cancelling || !run.can?.cancel.allowed}
					onclick={cancel}
				>
					{m.agents_cancel_run()}
				</mm-button>
			{:else}
				<span slot="actions" style="display: contents">
					<AskMarmot label={m.agents_ask_result()} />
				</span>
			{/if}
		</mm-page-header>
		{#if active && run.can && !run.can.cancel.allowed && run.can.cancel.reason}
			<mm-text variant="dense" tone="secondary" block>{run.can.cancel.reason}</mm-text>
		{/if}

		{#if runOnPast(run)}
			<mm-text variant="dense" tone="secondary" block>{runOnPast(run)}</mm-text>
		{/if}

		{#key runId}
			<WaitingChanges items={needs} ondecided={() => load(runId)} />
		{/key}

		{#if !canRead}
			<NoAccess compact thing={m.agents_no_read_thing()} reason={run.can?.read_result.reason} />
			{@render changes(run)}
		{:else}
			<mm-panel heading={m.agents_result_heading()} icon="article" padding="default">
				<div class="answer" aria-live="polite">
					{#if active}
						<p class="quiet working">
							{run.status === 'pending'
								? run.error || m.agents_waiting_to_start()
								: m.agents_working()}
						</p>
					{:else if run.result}
						<RunResult result={run.result} />
						{#if run.status === 'failed' && run.error}
							<mm-text variant="dense" tone="secondary" block>{run.error}</mm-text>
						{/if}
					{:else if run.error}
						<p class="failure">{run.error}</p>
					{:else}
						<p class="quiet">{m.agents_result_none()}</p>
					{/if}
				</div>
			</mm-panel>

			{@render changes(run)}

			<RunStart detail={run.trigger_detail} />

			<!-- How it got there matters while it works; afterwards the result comes first and the steps are one press away -->
			{#if active || steps.length}
				<mm-disclosure
					summary={m.agents_what_it_did()}
					open={active || stepsShown}
					onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (stepsShown = e.detail.open)}
				>
					<div class="stream">
						<RunSteps {steps} folded={!stepsOpen && !active} onunfold={() => (stepsOpen = true)} />
						{#if stepsOpen && !active}
							<div>
								<mm-button
									variant="text"
									size="sm"
									expanded="true"
									onclick={() => (stepsOpen = false)}
								>
									{m.agents_show_fewer()}
								</mm-button>
							</div>
						{/if}
						{#if run.status === 'running'}
							<p class="quiet working">{m.agents_working()}</p>
						{/if}
					</div>
				</mm-disclosure>
			{/if}
		{/if}
		<div bind:this={end} class="end"></div>
	</div>
{/if}

<style>
	.run {
		display: grid;
		gap: var(--space-6);
		max-width: 64rem;
	}
	.answer {
		display: grid;
		gap: var(--space-2);
	}
	.answer > .quiet {
		margin: 0;
	}
	.facts {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-2);
		color: var(--mm-text-2);
		font-variant-numeric: tabular-nums;
	}
	.stream {
		display: grid;
		gap: var(--space-1);
		padding-block-start: var(--space-3);
	}
	.quiet {
		margin: var(--space-2) 0;
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	.working::after {
		content: '';
		display: inline-block;
		width: 1.5em;
		text-align: start;
		animation: dots 1.2s steps(4, end) infinite;
	}
	@keyframes dots {
		0% {
			content: '';
		}
		25% {
			content: '.';
		}
		50% {
			content: '..';
		}
		75% {
			content: '...';
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.working::after {
			animation: none;
			content: '...';
		}
	}
	.failure {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.end {
		height: 1px;
	}
</style>
