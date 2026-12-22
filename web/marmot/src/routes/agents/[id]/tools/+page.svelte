<script lang="ts">
	import { opensRow } from '#lib/agents/rowClick.ts';
	import '@marmotdata/elements/filter-pill.js';
	import '@marmotdata/elements/toolbar.js';
	import { onDestroy, untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import type { MmPageChangeDetail } from '@marmotdata/elements/classes/pagination.js';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { getAgent, isAgentsNotEnabled, listProposals } from '#lib/agents/api.ts';
	import { dayHeading, timeOfDay } from '#lib/agents/rows.ts';
	import { changeHref } from '#lib/agents/links.ts';
	import { proposalPill } from '#lib/agents/tools.ts';
	import AgentToolList from '#components/agents/AgentToolList.svelte';
	import type { ProposalStatus, Agent, AgentProposal } from '#lib/agents/api.ts';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';

	// What an agent may use and what it has done with it: the tools it reads with, the changes it may propose with who approves each, then every change it made or tried to make, newest first under the day it happened. Changes still waiting are on the agent page.
	const PAGE_SIZE = 25;
	// Everything but what still waits for a decision
	const CHANGES: ProposalStatus[] = [
		'executing',
		'succeeded',
		'failed',
		'stale',
		'rejected',
		'expired',
		'refused',
		'undone'
	];
	type Pill = 'rejected' | 'failed' | 'undone';

	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));
	let canManage = $derived(holdsAtRoot($myAccess, 'tasks:manage'));

	let agentId = $derived(page.params.id ?? '');
	let agent = $state<Agent | null>(null);
	let changes = $state<AgentProposal[]>([]);
	let total = $state(0);
	let counts = $state<Partial<Record<ProposalStatus, number>>>({});
	// Every change the agent made, whatever the search, for the line under the title
	let allChanges = $state<number | null>(null);
	let search = $state('');
	let pill = $state<Pill | ''>('');
	let pageNumber = $state(1);
	let loading = $state(true);
	let loadError = $state('');
	let notEnabled = $state(false);
	let searchTimer: ReturnType<typeof setTimeout> | undefined;
	let latest = 0;

	let agentName = $derived(agent?.name ?? m.agents_fallback_name());
	let agentHref = $derived(resolve('/agents/[id]', { id: agentId }));
	let filtered = $derived(!!search.trim() || !!pill);
	let pills = $derived<{ status: Pill; label: string }[]>([
		{ status: 'rejected', label: m.agents_proposal_rejected() },
		{ status: 'failed', label: m.agents_proposal_failed() },
		{ status: 'undone', label: m.agents_proposal_undone() }
	]);
	// The changes on this page under the day each happened
	let days = $derived.by(() => {
		const out: { day: string; changes: AgentProposal[] }[] = [];
		for (const change of changes) {
			const day = dayHeading(changedAt(change));
			const last = out[out.length - 1];
			if (last?.day === day) last.changes.push(change);
			else out.push({ day, changes: [change] });
		}
		return out;
	});

	$effect(() => {
		setCrumbs([
			{ label: m.agents_heading(), href: resolve('/agents') },
			{ label: agentName, href: agentHref },
			{ label: m.agents_tools_heading() }
		]);
	});

	function changedAt(p: AgentProposal): string {
		return p.finished_at || p.decided_at || p.executed_at || p.proposed_at;
	}

	// Who let it through, or why nobody did
	function whoLine(p: AgentProposal): string {
		if (p.status === 'rejected' && p.decided_by)
			return m.agents_rejected_by({ name: p.decided_by });
		if (p.approvals.length)
			return m.agents_approved_by({ names: p.approvals.map((a) => a.username).join(', ') });
		if (p.approvals_required === 0) return m.agents_no_approval_needed();
		if (p.status === 'expired') return m.agents_change_expired();
		return '';
	}

	async function load(id: string) {
		const request = ++latest;
		loading = true;
		loadError = '';
		try {
			const words = search.trim();
			const [loaded, list] = await Promise.all([
				agent?.id === id ? Promise.resolve(agent) : getAgent(id),
				listProposals({
					agentId: id,
					status: pill ? [pill] : CHANGES,
					search: words || undefined,
					counts: true,
					limit: PAGE_SIZE,
					offset: (pageNumber - 1) * PAGE_SIZE
				})
			]);
			if (request !== latest) return;
			agent = loaded;
			changes = list.proposals;
			total = list.total;
			counts = list.counts ?? {};
			if (!words) allChanges = CHANGES.reduce((sum, s) => sum + (counts[s] ?? 0), 0);
		} catch (err) {
			if (isAgentsNotEnabled(err)) notEnabled = true;
			else if (request === latest)
				loadError = err instanceof Error ? err.message : m.agents_error_history();
		} finally {
			if (request === latest) loading = false;
		}
	}

	$effect(() => {
		const id = agentId;
		untrack(() => {
			search = '';
			pill = '';
			pageNumber = 1;
			allChanges = null;
			load(id);
		});
	});

	function onSearch(value: string) {
		search = value;
		clearTimeout(searchTimer);
		searchTimer = setTimeout(() => {
			pageNumber = 1;
			load(agentId);
		}, 250);
	}

	function setPill(status: Pill, pressed: boolean) {
		pill = pressed ? status : '';
		pageNumber = 1;
		load(agentId);
	}

	function clearFilters() {
		search = '';
		pill = '';
		pageNumber = 1;
		load(agentId);
	}

	onDestroy(() => clearTimeout(searchTimer));
</script>

<svelte:head>
	<title>{m.agents_tools_page_title({ name: agentName })}</title>
</svelte:head>

{#if ($myAccess.checked && !canView) || notEnabled}
	<div class="mm-stack" style="--mm-gap: var(--space-5)">
		<mm-page-header heading={m.agents_heading()}></mm-page-header>
		<AgentsUnavailable reason={$myAccess.checked && !canView ? 'no-access' : 'not-enabled'} />
	</div>
{:else}
	<div class="mm-stack page" style="--mm-gap: var(--space-6)">
		<mm-page-header heading={m.agents_tools_heading()} back-href={agentHref} back-label={agentName}>
			{#if agent && canManage}
				<mm-button slot="actions" icon="edit" href={resolve('/agents/[id]/edit', { id: agentId })}>
					{m.common_edit()}
				</mm-button>
			{/if}
		</mm-page-header>

		{#if loadError}
			<mm-callout tone="danger" heading={m.agents_error_history()}>
				{loadError}
				<mm-button slot="actions" size="sm" onclick={() => load(agentId)}>
					{m.common_retry()}
				</mm-button>
			</mm-callout>
		{:else if !agent}
			<mm-skeleton loading count={6}></mm-skeleton>
		{:else}
			<AgentToolList {agent} />

			<mm-section level={2}>
				<span slot="heading" class="mm-cluster">
					{m.agents_changes_made()}<mm-count value={allChanges ?? 0}></mm-count>
				</span>
				{@render history()}
			</mm-section>
		{/if}
	</div>
{/if}

{#snippet history()}
	{#if allChanges === 0 && !filtered && !loading}
		<mm-text variant="dense" tone="secondary" block>{m.agents_changes_none()}</mm-text>
	{:else}
		<div class="mm-stack" style="--mm-gap: var(--space-3)">
			<mm-toolbar label={m.agents_changes_filter_label()}>
				<mm-search-field
					label={m.agents_changes_search()}
					hide-label
					placeholder={m.agents_changes_search()}
					shortcut="/"
					value={search}
					style="inline-size: min(20rem, 100%)"
					onmm-input={(e: CustomEvent<MmValueDetail>) => onSearch(e.detail.value)}
				></mm-search-field>
				{#each pills as p (p.status)}
					{#if (counts[p.status] ?? 0) > 0 || pill === p.status}
						<mm-filter-pill
							pressed={pill === p.status}
							count={counts[p.status] ?? 0}
							onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
								setPill(p.status, e.detail.pressed)}
						>
							{p.label}
						</mm-filter-pill>
					{/if}
				{/each}
			</mm-toolbar>

			{#if loading && changes.length === 0}
				<mm-skeleton loading count={6}></mm-skeleton>
			{:else if changes.length === 0}
				<mm-empty-state compact heading={m.agents_changes_no_match()}>
					<mm-button slot="action" variant="secondary" onclick={clearFilters}>
						{m.agents_clear_filters()}
					</mm-button>
				</mm-empty-state>
			{:else}
				{#each days as group (group.day)}
					<section class="day">
						<h3 class="day-heading">{group.day}</h3>
						<mm-list aria-label={group.day}>
							{#each group.changes as change (change.id)}
								{@const state = proposalPill(change.status)}
								<mm-list-item href={changeHref(change.id)} secondary={whoLine(change)}>
									<span slot="start" class="time">{timeOfDay(changedAt(change))}</span>
									{change.summary}
									<mm-status-pill slot="end" state={state.state} live={state.live} use:opensRow>
										{state.label}
									</mm-status-pill>
								</mm-list-item>
							{/each}
						</mm-list>
					</section>
				{/each}
			{/if}

			{#if total > PAGE_SIZE}
				<mm-pagination
					label={m.agents_changes_pagination_label()}
					page={pageNumber}
					page-size={PAGE_SIZE}
					page-sizes=""
					{total}
					onmm-page-change={(e: CustomEvent<MmPageChangeDetail>) => {
						pageNumber = e.detail.page;
						load(agentId);
					}}
				></mm-pagination>
			{/if}
		</div>
	{/if}
{/snippet}

<style>
	.page {
		max-width: 64rem;
	}
	.day {
		display: grid;
		gap: var(--space-1);
	}
	.day-heading {
		margin: var(--space-2) 0 0;
		color: var(--mm-text-2);
		font: var(--text-label);
	}
	.time {
		min-inline-size: 3rem;
		color: var(--mm-text-2);
		font: var(--text-caption);
		font-variant-numeric: tabular-nums;
	}
</style>
