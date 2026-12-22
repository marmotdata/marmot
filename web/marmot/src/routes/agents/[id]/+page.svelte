<script lang="ts">
	import '@marmotdata/elements/filter-pill.js';
	import '@marmotdata/elements/toolbar.js';
	import { onDestroy, onMount, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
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
		renameAgent,
		resumeAgent,
		resumeAgentActions,
		runHeldEvents,
		runAgentNow
	} from '#lib/agents/api.ts';
	import { isActive } from '#lib/agents/format.ts';
	import {
		formatStamp,
		needsAttention,
		nextLine,
		reachLine,
		runAt,
		agentPill,
		agentProviders
	} from '#lib/agents/rows.ts';
	import type { RunKind, Agent, AgentProposal, AgentRun } from '#lib/agents/api.ts';
	import LatestResult from '#components/agents/LatestResult.svelte';
	import OutcomeBadge from '#components/agents/OutcomeBadge.svelte';
	import RunHistory from '#components/agents/RunHistory.svelte';
	import ShowMore from '#components/agents/ShowMore.svelte';
	import AgentLogos from '#components/agents/AgentLogos.svelte';
	import AgentNeedsYou, {
		byUrgency,
		proposalItem,
		agentItem
	} from '#components/agents/AgentNeedsYou.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';
	import AgentFacts from '#components/agents/AgentFacts.svelte';
	import SwitchOnNote from '#components/agents/SwitchOnNote.svelte';
	import { mayReadResults } from '#lib/agents/access.ts';
	import { loadModels, modelRemoved, noModels } from '#lib/agents/models.ts';
	import { userProfile } from '#lib/stores/user.ts';

	// One agent: what it is and how it last went in the header, why it is paused or what it waits for, what waits on the viewer, what it does, its latest result, then every run a page at a time. Everything people do to an agent sits in the header.
	const PAGE_SIZE = 25;
	const POLL_MS = 5000;
	const WAITING_LIMIT = 50;

	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));
	let canManage = $derived(holdsAtRoot($myAccess, 'tasks:manage'));

	let agentId = $derived(page.params.id ?? '');
	let agent = $state<Agent | null>(null);
	let canRead = $derived(mayReadResults($myAccess, agent, $userProfile?.id));
	let models = $state(noModels);
	let notEnabled = $state(false);
	let loadError = $state('');

	let runs = $state<AgentRun[]>([]);
	let runsTotal = $state(0);
	let runCounts = $state<Record<RunKind, number>>({ problems: 0, changes: 0 });
	let runKind = $state<RunKind | ''>('');
	let runsLoading = $state(true);
	let runsError = $state('');
	let pageNumber = $state(1);

	let waiting = $state<AgentProposal[]>([]);

	let busy = $state<'' | 'toggle' | 'actions' | 'run'>('');
	// Renaming turns the heading into a field in place; the name is the only thing it changes
	let renaming = $state(false);
	let newName = $state('');
	let renameError = $state('');
	let renameSaving = $state(false);
	let pollTimer: ReturnType<typeof setTimeout> | undefined;

	let agentName = $derived(agent?.name ?? m.agents_fallback_name());
	// The prompt starts clamped to two lines; Show all only appears when the clamp hides something
	let promptOpen = $state(false);
	let promptEl = $state<HTMLElement | null>(null);
	let promptLong = $state(false);
	$effect(() => {
		void agent?.prompt;
		const el = promptEl;
		if (!el || promptOpen) return;
		// Measured again as fonts load and the page narrows
		const observer = new ResizeObserver(() => (promptLong = el.scrollHeight > el.clientHeight + 1));
		observer.observe(el);
		return () => observer.disconnect();
	});

	let pill = $derived(agent ? agentPill(agent) : null);
	let facts = $derived.by(() => {
		if (!agent) return [];
		return [
			agent.last_run ? formatStamp(runAt(agent.last_run)) : m.agents_never_run(),
			nextLine(agent),
			reachLine(agent)
		].filter(Boolean);
	});
	let needs = $derived(
		agent
			? byUrgency([
					...waiting.map((p) => proposalItem(p, 'agent')),
					// A paused agent says why above, so only a run that went wrong is listed
					...(agent.enabled && needsAttention(agent) ? [agentItem(agent)] : [])
				])
			: []
	);
	let writes = $derived((agent?.actions ?? []).some((b) => !!b.risk));
	let toolsHref = $derived(resolve('/agents/[id]/tools', { id: agentId }));
	let switchOn = $derived(agent?.needs_switching_on ?? []);
	// A pinned model that is gone pauses the agent; it never moves to another model without someone choosing it
	let modelGone = $derived(
		!!agent &&
			(modelRemoved(models, agent.model_connection_id) ||
				(!agent.enabled && agent.last_run?.error_code === 'model_unavailable'))
	);
	let pausedReason = $derived(
		agent && !agent.enabled && !switchOn.length ? (agent.disabled_reason ?? '') : ''
	);
	let runKinds = $derived<{ kind: RunKind; label: string }[]>([
		{ kind: 'problems', label: m.agents_runs_problems() },
		{ kind: 'changes', label: m.agents_runs_changes() }
	]);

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
			if (id === agentId) waiting = list.proposals;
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
				kind: runKind || undefined,
				limit: PAGE_SIZE,
				offset: (pageNumber - 1) * PAGE_SIZE
			});
			if (id !== agentId) return;
			runs = result.runs;
			runsTotal = result.total;
			runCounts = result.counts;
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
		runKind = '';
		pageNumber = 1;
		waiting = [];
		loadError = '';
		notEnabled = false;
		promptOpen = false;
		// Only the agent id starts a reload; what the loaders read along the way does not
		untrack(() => {
			loadAgent(id);
			loadRuns(id);
			loadWaiting(id);
		});
	});

	$effect(() => {
		setCrumbs([{ label: m.agents_heading(), href: resolve('/agents') }, { label: agentName }]);
	});

	onMount(() => {
		userProfile.load();
		loadModels().then((found) => (models = found));
	});

	onDestroy(() => clearTimeout(pollTimer));

	function setKind(kind: RunKind, pressed: boolean) {
		runKind = pressed ? kind : '';
		pageNumber = 1;
		loadRuns(agentId);
	}

	// Pausing and resuming leave the agent's owner alone, unlike saving it
	async function toggle() {
		if (!agent) return;
		const on = !agent.enabled;
		busy = 'toggle';
		try {
			const updated = on ? await resumeAgent(agent.id) : await pauseAgent(agent.id);
			if (updated) agent = { ...agent, ...updated };
			else await loadAgent(agent.id);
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

	function startRename() {
		if (!agent) return;
		newName = agent.name;
		renameError = '';
		renaming = true;
	}

	function focusOnOpen(node: HTMLElement) {
		void customElements.whenDefined(node.localName).then(() => node.focus());
	}

	async function saveRename(e: Event) {
		e.preventDefault();
		if (!agent) return;
		const name = newName.trim();
		if (!name || name === agent.name) {
			renaming = false;
			return;
		}
		renameSaving = true;
		try {
			agent = await renameAgent(agent.id, name);
			renaming = false;
			toasts.success(m.agents_renamed_toast({ name: agent.name }));
		} catch (err) {
			renameError = err instanceof Error ? err.message : m.agents_error_rename();
		} finally {
			renameSaving = false;
		}
	}

	// Pause and resume only mean something for an agent that runs on its own; a paused agent can always be resumed
	let runsOnItsOwn = $derived(
		!!agent &&
			(agent.trigger?.type === 'schedule' ||
				agent.trigger?.type === 'event' ||
				(agent.trigger?.type === 'once' && !!agent.next_run_at))
	);
	let oneOff = $derived(agent?.trigger?.type === 'once' || agent?.trigger?.type === 'manual');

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
		if (value === 'repeat' && agent)
			goto(resolve('/agents/[id]/edit', { id: agent.id }), { state: { repeat: true } });
		if (value === 'rename') startRename();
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
		<mm-page-header
			heading={agent.name}
			back-href={resolve('/agents')}
			back-label={m.agents_heading()}
		>
			<span slot="leading"><AgentLogos providers={agentProviders(agent)} align={false} /></span>
			{#if renaming}
				<form slot="heading" class="rename" onsubmit={saveRename}>
					<mm-text-field
						label={m.common_name()}
						hide-label
						use:focusOnOpen
						value={newName}
						error={renameError}
						style="inline-size: min(32rem, 100%)"
						onmm-input={(e: CustomEvent<{ value: string }>) => (newName = e.detail.value)}
						onkeydown={(e: KeyboardEvent) => {
							if (e.key === 'Escape') renaming = false;
						}}
					></mm-text-field>
					<mm-button type="submit" variant="primary" loading={renameSaving} disabled={renameSaving}>
						{m.common_save()}
					</mm-button>
					<mm-button variant="ghost" onclick={() => (renaming = false)}>
						{m.common_cancel()}
					</mm-button>
				</form>
			{/if}
			<span slot="description" class="facts">
				{#if pill}
					<OutcomeBadge {pill} />
				{/if}
				<span>{facts.join(' · ')}</span>
			</span>
			{#if canManage}
				<mm-menu-button
					slot="actions"
					variant="ghost"
					icon="more-horiz"
					icon-only
					label={m.agents_actions_aria({ name: agent.name })}
				>
					<mm-menu onmm-select={onMenu}>
						{#if runsOnItsOwn || !agent.enabled}
							<mm-menu-item
								value="toggle"
								icon={agent.enabled ? 'pause' : 'play-arrow'}
								disabled={!!busy}
							>
								{agent.enabled ? m.agents_pause() : m.agents_resume()}
							</mm-menu-item>
						{/if}
						{#if writes || agent.actions_paused}
							<mm-menu-item
								value="actions"
								icon={agent.actions_paused ? 'play-arrow' : 'pause'}
								disabled={!!busy}
							>
								{agent.actions_paused ? m.agents_resume_actions() : m.agents_pause_actions()}
							</mm-menu-item>
						{/if}
						{#if oneOff}
							<mm-menu-item value="repeat" icon="schedule">
								{m.agents_repeat_button()}
							</mm-menu-item>
						{/if}
						<mm-menu-item value="rename" icon="edit">{m.agents_rename_agent()}</mm-menu-item>
						<mm-menu-separator></mm-menu-separator>
						<mm-menu-item value="delete" icon="delete" danger>
							{m.agents_delete_button()}
						</mm-menu-item>
					</mm-menu>
				</mm-menu-button>
				<mm-button slot="actions" icon="build" href={toolsHref}>
					{m.agents_tools_heading()}
				</mm-button>
				<mm-button slot="actions" icon="edit" href={resolve('/agents/[id]/edit', { id: agent.id })}>
					{m.common_edit()}
				</mm-button>
				<mm-button
					slot="actions"
					icon="play-arrow"
					loading={busy === 'run'}
					disabled={!!busy}
					onclick={runNow}
				>
					{m.agents_run_now()}
				</mm-button>
			{:else}
				<mm-button slot="actions" icon="build" href={toolsHref}>
					{m.agents_tools_heading()}
				</mm-button>
			{/if}
		</mm-page-header>

		{#if modelGone}
			<mm-callout tone="warning" heading={m.agents_model_gone_heading()}>
				{pausedReason || m.agents_model_removed_choose()}
				{#if canManage}
					<mm-button slot="actions" size="sm" href={resolve('/agents/[id]/edit', { id: agent.id })}>
						{m.agents_choose_model()}
					</mm-button>
				{/if}
			</mm-callout>
		{:else if pausedReason}
			<mm-callout tone="warning" heading={m.agents_paused_heading()}>
				{pausedReason}
				{#if canManage}
					<mm-button
						slot="actions"
						size="sm"
						icon="play-arrow"
						loading={busy === 'toggle'}
						disabled={!!busy}
						onclick={toggle}
					>
						{m.agents_resume()}
					</mm-button>
				{/if}
			</mm-callout>
		{/if}

		<SwitchOnNote needs={switchOn} saved />

		{#if agent.held_events}
			<!-- A flood is held rather than run, so somebody decides whether it was worth the runs -->
			<mm-callout tone="warning" heading={m.agents_held_heading()}>
				{m.agents_held_body({ count: agent.held_events, formatted: String(agent.held_events) })}
				{#if canManage}
					<mm-button
						slot="actions"
						size="sm"
						icon="play-arrow"
						loading={releasing === 'run'}
						disabled={!!releasing}
						onclick={() => release('run')}
					>
						{m.agents_held_run()}
					</mm-button>
					<mm-button
						slot="actions"
						size="sm"
						variant="ghost"
						loading={releasing === 'discard'}
						disabled={!!releasing}
						onclick={() => release('discard')}
					>
						{m.agents_held_discard()}
					</mm-button>
				{/if}
			</mm-callout>
		{/if}

		{#if agent.actions_paused}
			<mm-callout tone="warning" compact heading={m.agents_actions_paused_heading()}>
				{agent.actions_paused_reason ?? ''}
			</mm-callout>
		{/if}

		<AgentNeedsYou items={needs} />

		<mm-section level={2} heading={m.agents_what_it_does()}>
			<div class="mm-stack" style="--mm-gap: var(--space-5)">
				<div class="asked">
					<p class="prompt" class:clamped={!promptOpen} bind:this={promptEl}>{agent.prompt}</p>
					{#if promptLong || promptOpen}
						<ShowMore
							label={promptOpen ? m.agents_show_less() : m.agents_show_whole()}
							expanded={promptOpen}
							onclick={() => (promptOpen = !promptOpen)}
						/>
					{/if}
				</div>
				<AgentFacts {agent} {models} />
			</div>
		</mm-section>

		<div>
			<LatestResult {agent} {canRead} />
		</div>

		<mm-section level={2}>
			<span slot="heading" class="mm-cluster">
				{m.agents_runs_title()}<mm-count value={runsTotal}></mm-count>
			</span>
			<div class="mm-stack" style="--mm-gap: var(--space-3)">
				{#if runKinds.some((k) => runCounts[k.kind] > 0 || runKind === k.kind)}
					<mm-toolbar label={m.agents_runs_filter_label()}>
						{#each runKinds as k (k.kind)}
							{#if runCounts[k.kind] > 0 || runKind === k.kind}
								<mm-filter-pill
									pressed={runKind === k.kind}
									count={runCounts[k.kind]}
									onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
										setKind(k.kind, e.detail.pressed)}
								>
									{k.label}
								</mm-filter-pill>
							{/if}
						{/each}
					</mm-toolbar>
				{/if}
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
			</div>
		</mm-section>
	</div>
{/if}

<style>
	.page {
		max-width: 64rem;
	}
	.rename {
		display: flex;
		align-items: flex-start;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.facts {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-2);
		color: var(--mm-text-2);
		font-variant-numeric: tabular-nums;
	}
	.asked {
		display: grid;
		gap: var(--space-1);
		justify-items: start;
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
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
	}
</style>
