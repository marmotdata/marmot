<script lang="ts">
	import { onDestroy, onMount, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot, onAccessChange } from '#lib/iam/myAccess.ts';
	import { ApiError, isLimitExceeded, toasts } from '#lib/stores/toast.ts';
	import {
		deleteAgent,
		discardHeldEvents,
		getAgent,
		isAgentsNotEnabled,
		listProposals,
		listAgentRuns,
		pauseAgent,
		pauseAgentActions,
		resumeAgent,
		resumeAgentActions,
		runHeldEvents,
		runAgentNow
	} from '#lib/agents/api.ts';
	import { isActive } from '#lib/agents/format.ts';
	import { agentPill, agentProviders, formatStamp, nextLine, runAt } from '#lib/agents/rows.ts';
	import type { Agent, AgentProposal, AgentRun } from '#lib/agents/api.ts';
	import LatestResult from '#components/agents/LatestResult.svelte';
	import OutcomeBadge from '#components/agents/OutcomeBadge.svelte';
	import RunHistory from '#components/agents/RunHistory.svelte';
	import AgentLogos from '#components/agents/AgentLogos.svelte';
	import { isStarting } from '#lib/changes/view.ts';
	import { byUrgency, proposalItem } from '#lib/agents/waiting.ts';
	import WaitingChanges from '#components/changes/WaitingChanges.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';
	import AgentSetup from '#components/agents/AgentSetup.svelte';
	import AskMarmot from '#components/agents/AskMarmot.svelte';
	import ChangesMade from '#components/agents/ChangesMade.svelte';
	import SwitchOnNote from '#components/agents/SwitchOnNote.svelte';
	import { limitReached } from '#lib/agents/month.ts';
	import { loadModels, modelRemoved, noModels } from '#lib/agents/models.ts';

	// One agent, all of it on this page: how it last went in the header, why it is paused or what it waits for, the changes that wait for approval, what it last found, what it does and may change, what it has changed, then every run. Everything people do to an agent sits in the header, and what a person may do is what the server says.
	const PAGE_SIZE = 10;
	const POLL_MS = 5000;
	const WAITING_LIMIT = 50;

	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));

	let agentId = $derived(page.params.id ?? '');
	let agent = $state<Agent | null>(null);
	let models = $state(noModels);
	let notEnabled = $state(false);
	let loadError = $state('');

	let runs = $state<AgentRun[]>([]);
	let runsTotal = $state(0);
	let runsLoading = $state(true);
	let runsError = $state('');
	let pageNumber = $state(1);

	let waiting = $state<AgentProposal[]>([]);

	let busy = $state<'' | 'toggle' | 'actions' | 'run'>('');
	let pollTimer: ReturnType<typeof setTimeout> | undefined;
	let waitingTimer: ReturnType<typeof setTimeout> | undefined;
	let agentGone = false;

	let agentName = $derived(agent?.name ?? m.agents_fallback_name());
	let pill = $derived(agent ? agentPill(agent) : null);
	let facts = $derived.by(() => {
		if (!agent) return [];
		return [
			agent.last_run ? formatStamp(runAt(agent.last_run)) : m.agents_never_run(),
			agent.limit_reached_until ? '' : nextLine(agent)
		].filter(Boolean);
	});
	let needs = $derived(byUrgency(waiting.map((p) => proposalItem(p, 'agent'))));
	// Why a button is off, once each, and not what the page says below: why the agent is paused and what it waits for
	const saidBelow = (code?: string) =>
		code === 'needs_switching_on'
			? switchOn.length > 0
			: code === 'paused' && (!!pausedReason || resumable);
	let refusals = $derived(
		agent
			? [
					...new Set(
						[agent.can.change, agent.can.run]
							.filter((o) => !o.allowed && o.reason && !saidBelow(o.code))
							.map((o) => o.reason as string)
					)
				]
			: []
	);
	let writes = $derived((agent?.actions ?? []).some((b) => !!b.risk));
	// A paused agent cannot be run, so Resume takes the place of Run now for whoever may resume it
	let resumable = $derived(!!agent && !agent.enabled && agent.can.resume.allowed);
	let switchOn = $derived(agent?.needs_switching_on ?? []);
	// A pinned model that is gone pauses the agent; it never moves to another model without someone choosing it
	let modelGone = $derived(
		!!agent &&
			(modelRemoved(models, agent.model_connection_id) ||
				(!agent.enabled && agent.last_run?.error_code === 'model_unavailable'))
	);
	let limited = $derived(agent ? limitReached(agent) : '');
	let pausedReason = $derived(
		agent && !agent.enabled && !switchOn.length ? (agent.disabled_reason ?? '') : ''
	);

	async function loadAgent(id: string) {
		try {
			const loaded = await getAgent(id);
			if (id !== agentId) return;
			agent = loaded;
		} catch (err) {
			if (isAgentsNotEnabled(err)) notEnabled = true;
			else loadError = err instanceof Error ? err.message : m.agents_error_load();
		}
	}

	async function loadWaiting(id: string) {
		try {
			const list = await listProposals({
				agentId: id,
				status: ['pending', 'approving'],
				limit: WAITING_LIMIT
			});
			if (id !== agentId || agentGone) return;
			waiting = list.proposals;
			clearTimeout(waitingTimer);
			// Whether it needs the viewer shows once the plugin has started
			if (waiting.some(isStarting)) waitingTimer = setTimeout(() => loadWaiting(id), POLL_MS);
		} catch {
			// The page reads fine without them; each run lists its own
		}
	}

	// A quiet reload leaves the list as it is while the request is out, so polling does not flicker
	async function loadRuns(id: string, quiet = false) {
		clearTimeout(pollTimer);
		if (!quiet) runsLoading = true;
		try {
			const result = await listAgentRuns(id, {
				limit: PAGE_SIZE,
				offset: (pageNumber - 1) * PAGE_SIZE
			});
			if (id !== agentId) return;
			runs = result.runs;
			runsTotal = result.total;
			runsError = '';
			if (runs.some((run) => isActive(run.status)) || isActive(agent?.last_run?.status)) {
				pollTimer = setTimeout(() => {
					loadRuns(id, true);
					loadAgent(id);
					loadWaiting(id);
				}, POLL_MS);
			}
		} catch (err) {
			if (isAgentsNotEnabled(err)) notEnabled = true;
			else if (!quiet) {
				runsError = err instanceof Error ? err.message : m.agents_error_runs();
			}
		} finally {
			runsLoading = false;
		}
	}

	$effect(() => {
		const id = agentId;
		agent = null;
		runs = [];
		runsTotal = 0;
		pageNumber = 1;
		waiting = [];
		loadError = '';
		notEnabled = false;
		// Only the agent id starts a reload; what the loaders read along the way does not
		untrack(() => {
			loadAgent(id);
			loadRuns(id);
			loadWaiting(id);
		});
	});
	onAccessChange(() => {
		loadError = '';
		loadAgent(agentId);
		loadRuns(agentId, !!agent);
		loadWaiting(agentId);
	});

	$effect(() => {
		setCrumbs([{ label: m.agents_heading(), href: resolve('/agents') }, { label: agentName }]);
	});

	onMount(() => {
		loadModels().then((found) => (models = found));
	});

	onDestroy(() => {
		agentGone = true;
		clearTimeout(pollTimer);
		clearTimeout(waitingTimer);
	});

	// Pausing and resuming leave the agent's owner alone, unlike saving it
	async function toggle() {
		if (!agent) return;
		const on = !agent.enabled;
		busy = 'toggle';
		try {
			const updated = on ? await resumeAgent(agent.id) : await pauseAgent(agent.id);
			if (updated) agent = { ...agent, ...updated };
			else await loadAgent(agent.id);
			// Nobody can approve what a paused agent asked for
			loadWaiting(agent.id);
			toasts.success(
				on
					? m.agents_resumed_toast({ name: agentName })
					: m.agents_paused_toast({ name: agentName })
			);
		} catch (err) {
			// A resume by someone the agent does not run as is refused, with the reason in the message
			toasts.error(err instanceof Error ? err.message : m.agents_error_toggle());
		} finally {
			busy = '';
		}
	}

	async function toggleActions() {
		if (!agent) return;
		busy = 'actions';
		try {
			const updated = agent.actions_paused
				? await resumeAgentActions(agent.id)
				: await pauseAgentActions(agent.id);
			agent = { ...agent, ...updated };
			loadWaiting(agent.id);
			toasts.success(
				updated.actions_paused
					? m.agents_actions_paused_toast({ name: agentName })
					: m.agents_actions_resumed_toast({ name: agentName })
			);
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.agents_error_actions_toggle());
		} finally {
			busy = '';
		}
	}

	async function runNow() {
		if (!agent) return;
		busy = 'run';
		try {
			const run = await runAgentNow(agent.id);
			toasts.success(m.agents_run_started_toast({ name: agent.name }));
			if (run?.id) {
				goto(resolve('/agents/[id]/runs/[runId]', { id: agent.id, runId: run.id }));
			} else {
				pageNumber = 1;
				await loadRuns(agent.id, true);
			}
		} catch (err) {
			const message = err instanceof Error ? err.message : m.agents_error_run();
			if (err instanceof ApiError && isLimitExceeded(err)) toasts.warning(message);
			else toasts.error(message);
		} finally {
			busy = '';
		}
	}

	async function remove() {
		if (!agent) return;
		const ok = await MmConfirmDialog.confirm({
			heading: m.agents_delete_heading({ name: agent.name }),
			body: m.agents_delete_body(),
			confirmLabel: m.agents_delete_button(),
			confirmText: 'delete'
		});
		if (!ok) return;
		try {
			await deleteAgent(agent.id);
			toasts.success(m.agents_deleted_toast({ name: agent.name }));
			goto(resolve('/agents'));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.agents_error_delete());
		}
	}

	// Pause and resume only mean something for an agent that runs on its own; a paused agent can always be resumed
	let runsOnItsOwn = $derived(
		!!agent &&
			(agent.trigger?.type === 'schedule' ||
				agent.trigger?.type === 'event' ||
				(agent.trigger?.type === 'once' && !!agent.next_run_at))
	);

	let releasing = $state<'' | 'run' | 'discard'>('');

	async function release(how: 'run' | 'discard') {
		if (!agent) return;
		releasing = how;
		try {
			if (how === 'run') {
				const run = await runHeldEvents(agent.id);
				toasts.success(m.agents_held_run_toast());
				agent = { ...agent, held_events: 0 };
				if (run?.id) goto(resolve('/agents/[id]/runs/[runId]', { id: agent.id, runId: run.id }));
			} else {
				agent = { ...agent, ...(await discardHeldEvents(agent.id)) };
				toasts.success(m.agents_held_discard_toast());
			}
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.agents_held_error());
		} finally {
			releasing = '';
		}
	}

	function onMenu(e: CustomEvent<{ value: string }>) {
		const value = e.detail.value;
		if (value === 'toggle') toggle();
		if (value === 'actions') toggleActions();
		if (value === 'delete') remove();
	}
</script>

<svelte:head>
	<title>{m.agents_detail_page_title({ name: agentName })}</title>
</svelte:head>

{#if ($myAccess.checked && !canView) || notEnabled}
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<mm-page-header heading={m.agents_heading()}></mm-page-header>
		<AgentsUnavailable reason={$myAccess.checked && !canView ? 'no-access' : 'not-enabled'} />
	</div>
{:else if loadError}
	<mm-callout tone="danger" heading={m.agents_error_load()}>
		{loadError}
		<mm-button slot="actions" size="sm" href={resolve('/agents')}>
			{m.agents_back_to_agents()}
		</mm-button>
	</mm-callout>
{:else if !agent}
	<mm-skeleton loading count={6}></mm-skeleton>
{:else}
	<div class="mm-stack page" style="--mm-gap: var(--space-8)">
		<mm-page-header heading={agent.name}>
			<span slot="leading"><AgentLogos providers={agentProviders(agent)} align={false} /></span>
			<span slot="description" class="facts">
				{#if pill}
					<OutcomeBadge {pill} />
				{/if}
				<span>{facts.join(' · ')}</span>
			</span>
			<mm-menu-button
				slot="actions"
				variant="ghost"
				icon="more-horiz"
				icon-only
				label={m.agents_actions_aria({ name: agent.name })}
			>
				<mm-menu onmm-select={onMenu}>
					{#if runsOnItsOwn && agent.enabled}
						<mm-menu-item
							value="toggle"
							icon="pause"
							disabled={!!busy || !agent.can.change.allowed}
						>
							{m.agents_pause()}
						</mm-menu-item>
					{/if}
					{#if writes || agent.actions_paused}
						<mm-menu-item
							value="actions"
							icon={agent.actions_paused ? 'play-arrow' : 'pause'}
							disabled={!!busy || !agent.can.change.allowed}
						>
							{agent.actions_paused ? m.agents_resume_actions() : m.agents_pause_actions()}
						</mm-menu-item>
					{/if}
					<mm-menu-separator></mm-menu-separator>
					<mm-menu-item value="delete" icon="delete" danger disabled={!agent.can.change.allowed}>
						{m.agents_delete_button()}
					</mm-menu-item>
				</mm-menu>
			</mm-menu-button>
			<span slot="actions" style="display: contents">
				<AskMarmot label={m.agents_ask_agent()} />
			</span>
			<mm-button
				slot="actions"
				icon="edit"
				disabled={!agent.can.change.allowed}
				href={agent.can.change.allowed ? resolve('/agents/[id]/edit', { id: agent.id }) : undefined}
			>
				{m.common_edit()}
			</mm-button>
			{#if resumable}
				<mm-button
					slot="actions"
					icon="play-arrow"
					loading={busy === 'toggle'}
					disabled={!!busy}
					onclick={toggle}
				>
					{m.agents_resume()}
				</mm-button>
			{:else}
				<mm-button
					slot="actions"
					icon="play-arrow"
					loading={busy === 'run'}
					disabled={!!busy || !agent.can.run.allowed || !!agent.limit_reached_until}
					onclick={runNow}
				>
					{m.agents_run_now()}
				</mm-button>
			{/if}
		</mm-page-header>

		{#each refusals as reason (reason)}
			<mm-text variant="dense" tone="secondary" block>{reason}</mm-text>
		{/each}

		{#if modelGone}
			<mm-callout tone="warning" heading={m.agents_model_gone_heading()}>
				{pausedReason || m.agents_model_removed_choose()}
				{#if agent.can.change.allowed}
					<mm-button slot="actions" size="sm" href={resolve('/agents/[id]/edit', { id: agent.id })}>
						{m.agents_choose_model()}
					</mm-button>
				{/if}
			</mm-callout>
		{:else if pausedReason}
			<mm-callout tone="warning" heading={m.agents_paused_heading()}>
				{pausedReason}
			</mm-callout>
		{/if}

		{#if limited && agent.enabled}
			<mm-callout tone="warning" compact heading={limited}>
				{#if agent.can.change.allowed}
					<mm-button
						slot="actions"
						size="sm"
						href={`${resolve('/agents/[id]/edit', { id: agent.id })}?limit`}
					>
						{m.agents_limit_raise()}
					</mm-button>
				{/if}
			</mm-callout>
		{/if}

		<SwitchOnNote needs={switchOn} saved />

		{#if agent.held_events}
			<!-- A flood is held rather than run, so somebody decides whether it was worth the runs -->
			<mm-callout tone="warning" heading={m.agents_held_heading()}>
				{m.agents_held_body({ count: agent.held_events, formatted: String(agent.held_events) })}
				{#if agent.can.run.allowed || agent.can.change.allowed}
					<mm-button
						slot="actions"
						size="sm"
						icon="play-arrow"
						loading={releasing === 'run'}
						disabled={!!releasing || !agent.can.run.allowed}
						onclick={() => release('run')}
					>
						{m.agents_held_run()}
					</mm-button>
					<mm-button
						slot="actions"
						size="sm"
						variant="ghost"
						loading={releasing === 'discard'}
						disabled={!!releasing || !agent.can.change.allowed}
						onclick={() => release('discard')}
					>
						{m.agents_held_discard()}
					</mm-button>
				{/if}
			</mm-callout>
		{/if}

		{#if agent.actions_paused}
			<mm-callout tone="warning" heading={m.agents_actions_paused_heading()}>
				{agent.actions_paused_reason || m.agents_actions_paused_body()}
				<mm-button
					slot="actions"
					size="sm"
					icon="play-arrow"
					disabled={!!busy || !agent.can.change.allowed}
					onclick={toggleActions}
				>
					{m.agents_resume_actions()}
				</mm-button>
			</mm-callout>
		{/if}

		<!-- Another agent's waiting changes start afresh -->
		{#key agentId}
			<WaitingChanges
				items={needs}
				ondecided={() => {
					loadAgent(agentId);
					loadRuns(agentId, true);
					loadWaiting(agentId);
				}}
			/>
		{/key}

		<!-- What waits stands above, and all such a run has written so far is that it waits -->
		{#if !(agent.last_run?.waits_for_approval && agent.last_run.outcome === 'partial')}
			<LatestResult {agent} />
		{/if}

		<mm-section level={2} heading={m.agents_what_it_does()}>
			<AgentSetup {agent} {models} />
		</mm-section>

		<ChangesMade agentId={agent.id} expected={writes} />

		{#if runsTotal > 1 || runsError}
			<mm-section level={2}>
				<span slot="heading" class="mm-cluster">
					{m.agents_runs_title()}<mm-count value={runsTotal}></mm-count>
				</span>
				<RunHistory
					agentId={agent.id}
					{runs}
					total={runsTotal}
					{pageNumber}
					pageSize={PAGE_SIZE}
					loading={runsLoading}
					error={runsError}
					onpage={(next) => {
						pageNumber = next;
						loadRuns(agentId);
					}}
					onretry={() => loadRuns(agentId)}
				/>
			</mm-section>
		{/if}
	</div>
{/if}

<style>
	.page {
		max-width: 64rem;
	}
	.facts {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-2);
		color: var(--mm-text-2);
		font-variant-numeric: tabular-nums;
	}
</style>
