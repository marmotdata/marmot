<script lang="ts">
	import { untrack } from 'svelte';
	import type { MmPageChangeDetail } from '@marmotdata/elements/classes/pagination.js';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError } from '#lib/stores/toast.ts';
	import { actorName, askerName, phaseOf, pillOf, visible } from '#lib/changes/view.ts';
	import { listProposals } from '#lib/agents/api.ts';
	import { changeHref } from '#lib/agents/links.ts';
	import { opensRow } from '#lib/agents/rowClick.ts';
	import { dayAt } from '#lib/agents/rows.ts';
	import type { AgentProposal, ProposalStatus } from '#lib/agents/api.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// What an agent, or one run of it, changed or tried to change, newest first, each opening the change's own page. Those still waiting are above, so they are left out here, and an agent that never changed anything has no such section.
	let {
		agentId,
		runId,
		version = 0,
		expected
	}: {
		agentId: string;
		/** Only what this run asked for. */
		runId?: string;
		/** Another number has it look again, such as once a change no longer waits. */
		version?: number;
		/** The agent may change things, so not being allowed to see them is worth saying. */
		expected: boolean;
	} = $props();

	const PAGE_SIZE = 5;
	const DECIDED: ProposalStatus[] = [
		'executing',
		'succeeded',
		'failed',
		'stale',
		'rejected',
		'expired',
		'refused',
		'undone'
	];

	let changes = $state<AgentProposal[]>([]);
	let total = $state(0);
	let pageNumber = $state(1);
	let denied = $state(false);
	let error = $state('');
	let latest = 0;

	async function load(id: string, at: number, run = runId) {
		const request = ++latest;
		error = '';
		try {
			const list = await listProposals({
				agentId: id,
				runId: run,
				status: DECIDED,
				limit: PAGE_SIZE,
				offset: (at - 1) * PAGE_SIZE
			});
			if (request !== latest) return;
			changes = list.proposals;
			total = list.total;
			pageNumber = at;
		} catch (err) {
			if (request !== latest) return;
			if (err instanceof ApiError && err.status === 403) denied = true;
			else error = err instanceof Error ? err.message : m.agents_error_history();
		}
	}

	$effect(() => {
		const [id, run] = [agentId, runId];
		untrack(() => {
			changes = [];
			total = 0;
			denied = false;
			load(id, 1, run);
		});
	});

	let seen = untrack(() => version);
	$effect(() => {
		if (version === seen) return;
		seen = version;
		untrack(() => load(agentId, pageNumber));
	});

	// Who let it through, or why nobody did
	function who(p: AgentProposal): string {
		if (p.status === 'rejected' && p.decided_by)
			return (p.cancelled ? m.changes_cancelled_by : m.agents_rejected_by)({
				name: visible(p.decided_by_name || actorName(p.decided_by))
			});
		if (p.approvals.length)
			return m.agents_approved_by({
				names: p.approvals.map((a) => visible(a.name || a.username)).join(', ')
			});
		if (p.approvals_required === 0) return m.agents_no_approval_needed();
		return '';
	}

	function line(p: AgentProposal): string {
		const at = p.finished_at || p.decided_at || p.executed_at || p.proposed_at;
		// An undo is kept with the agent whose change it undoes, and a person asked for it
		const asked = p.undo_of ? m.agents_needs_undo({ name: askerName(p) }) : '';
		return [asked, dayAt(at), who(p)].filter(Boolean).join(' · ');
	}
</script>

{#if total || error || (denied && expected)}
	<mm-section level={2}>
		<span slot="heading" class="mm-cluster">
			{m.agents_changes_made()}{#if total}<mm-count value={total}></mm-count>{/if}
		</span>
		{#if denied}
			<NoAccess compact thing={m.agents_changes_thing()} />
		{:else if error}
			<mm-callout tone="danger" compact heading={m.agents_error_history()}>
				{error}
				<mm-button slot="actions" size="sm" onclick={() => load(agentId, pageNumber)}>
					{m.common_retry()}
				</mm-button>
			</mm-callout>
		{:else}
			<div class="mm-stack" style="--mm-gap: var(--space-3)">
				<mm-list aria-label={m.agents_changes_made()}>
					{#each changes as change (change.id)}
						{@const pill = pillOf(phaseOf(change), change)}
						<mm-list-item href={changeHref(change.id)} secondary={line(change)}>
							{visible(change.summary)}
							<mm-status-pill slot="end" status={pill.status} icon={pill.icon} use:opensRow>
								{pill.label}
							</mm-status-pill>
						</mm-list-item>
					{/each}
				</mm-list>
				{#if total > PAGE_SIZE}
					<mm-pagination
						label={m.agents_changes_pagination_label()}
						page={pageNumber}
						page-size={PAGE_SIZE}
						page-sizes=""
						{total}
						onmm-page-change={(e: CustomEvent<MmPageChangeDetail>) => load(agentId, e.detail.page)}
					></mm-pagination>
				{/if}
			</div>
		{/if}
	</mm-section>
{/if}
