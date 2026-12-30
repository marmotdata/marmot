<script lang="ts">
	import '@marmotdata/elements/change-request.js';
	import { tick } from 'svelte';
	import { resolve } from '$app/paths';
	import type { ChangeRequestState } from '@marmotdata/elements/classes/change-request.js';
	import { m } from '#lib/paraglide/messages.js';
	import { reportsToName } from '#lib/agents/format.ts';
	import { runAgentNow, wholeDraft } from '#lib/agents/api.ts';
	import { draftFromProposal, firstRunIsSafe, postsReceived } from '#lib/agents/draft.ts';
	import { pipelineHref } from '#lib/agents/links.ts';
	import { bySource } from '#lib/agents/review.ts';
	import {
		alertStarted,
		andList,
		asksWords,
		isDelivery,
		scopeWords,
		shortTools,
		startsDetails,
		startsLead
	} from '#lib/agents/steps.ts';
	import { AssistantError, type Action } from '#lib/assistant/api.ts';
	import { draftState, type DraftDetails, type DraftState } from '#lib/assistant/held.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { visible } from '#lib/changes/view.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import LongText from '#components/changes/LongText.svelte';

	// An agent Marmot drafted in chat, short enough to read at a glance: what wakes it, what it may use and change, whose access it uses and what would keep it paused. The rest is under Details and on New agent, which Edit opens. Nothing is saved until the person saves it. The words are the draft's and the server's, never the model's account of them.
	let { action }: { action: Action } = $props();

	let details = $derived((action.details ?? {}) as DraftDetails);
	let stands = $derived(draftState(action));
	let proposal = $derived(details.draft ? wholeDraft(details.draft) : null);
	let draft = $derived(proposal ? draftFromProposal(proposal) : null);
	let agent = $derived(details.agent);

	let doing = $state<'' | 'save' | 'run' | 'decline'>('');
	let started = $state('');
	let runId = $derived(started || agent?.run_id || '');
	let refused = $state('');
	let busy = $derived(!!doing || assistant.running);
	let detailsOpen = $state(false);
	let more = $state<HTMLElement | null>(null);
	let card = $state<HTMLElement | null>(null);

	const SHOWN: Record<DraftState, ChangeRequestState> = {
		open: 'pending',
		saved: 'done',
		closed: 'declined',
		lapsed: 'expired',
		deleted: 'done'
	};

	let heading = $derived(
		visible(agent?.name || proposal?.name || action.display?.title || action.summary)
	);
	let short = $derived(shortTools(draft?.actions ?? []));
	let reads = $derived(bySource((draft?.actions ?? []).filter((b) => b.risk === 0)));
	let writes = $derived((draft?.actions ?? []).filter((b) => b.risk > 0));
	let waitsFor = $derived(
		details.saves_paused
			? bySource((proposal?.needs_switching_on ?? []).map((n) => ({ ...n, source: n.pipeline })))
			: []
	);
	let waitsForNames = $derived(
		waitsFor.flatMap((g) => g.items.map((n) => visible(n.title || n.name)))
	);
	let notes = $derived(
		[
			...(proposal?.dropped ?? []),
			...(proposal?.model_warning ? [proposal.model_warning] : [])
		].map(visible)
	);
	let unsaved = $derived(details.does_not_save ?? '');
	let model = $derived(proposal?.runs_on?.name ?? '');
	let channel = $derived(
		proposal?.reports_to?.type === 'channel' ? reportsToName(proposal.reports_to) : ''
	);
	let reportsTo = $derived(proposal?.reports_to?.name ? reportsToName(proposal.reports_to) : '');

	let runs = $derived(
		!!draft && !!model && !details.saves_paused && firstRunIsSafe(draft, proposal?.reports_to)
	);

	// The button that was pressed went off while it was sent, or went away, and took the focus with it
	async function keepFocus() {
		await tick();
		const at = document.activeElement;
		if (!at || at === document.body) card?.focus({ preventScroll: true });
	}

	// The agent is saved whatever becomes of its run
	async function start(id: string) {
		try {
			started = (await runAgentNow(id))?.id ?? '';
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.agents_error_run());
		}
	}

	async function showAll() {
		detailsOpen = true;
		await tick();
		more?.focus();
	}

	async function decide(what: 'save' | 'run' | 'decline') {
		if (doing || assistant.running) return;
		doing = what;
		refused = '';
		try {
			const done = await assistant.decideHeld(
				action.id,
				what !== 'decline',
				what !== 'decline' ? { version: details.version ?? '' } : undefined
			);
			const saved = (done.details as DraftDetails | undefined)?.agent ?? agent;
			if (what === 'run' && saved) await start(saved.id);
		} catch (err) {
			const code = err instanceof AssistantError ? err.code : '';
			const said = err instanceof AssistantError ? err.detail : '';
			// Whatever was refused, how the draft stands now is worth reading again, and an agent saved in the meantime says so by itself
			await assistant.reread();
			if (stands !== 'open' && code !== 'draft_lapsed') return;
			refused =
				code === 'lost'
					? m.assistant_draft_lost()
					: said || (code === 'busy' ? m.assistant_error_busy() : m.agents_error_create());
		} finally {
			doing = '';
			void keepFocus();
		}
	}
</script>

<div class="card" tabindex="-1" bind:this={card}>
	<mm-change-request
		kicker={stands === 'saved' || stands === 'deleted'
			? m.assistant_draft_kicker_saved()
			: m.assistant_draft_kicker()}
		{heading}
		state={action.status === 'dismissed' && stands === 'closed' ? 'dismissed' : SHOWN[stands]}
		{busy}
		class:open={stands === 'open'}
	>
		{#if stands === 'open' && proposal && draft}
			<div class="draft">
				{#if proposal.summary}<LongText text={proposal.summary} />{/if}
				<mm-description-list>
					<mm-description term={m.agents_steps_starts()}>
						{visible(startsLead(draft))}
					</mm-description>
					{#if short.uses}
						<mm-description term={m.agents_steps_looks()}>{visible(short.uses)}</mm-description>
					{/if}
					<mm-description term={m.agents_steps_may()}>
						{#each short.changes as change (change.key)}
							<div>
								{visible(change.title)} ·
								{#if change.asks}{m.assistant_draft_asks()}{:else}<strong>
										{m.assistant_draft_free()}
									</strong>{/if}
							</div>
						{:else}
							{m.assistant_draft_nothing()}
						{/each}
						{#if short.more}
							<mm-button size="sm" variant="text" onclick={showAll}>
								{m.assistant_draft_more({ count: short.more })}
							</mm-button>
						{/if}
					</mm-description>
					<mm-description term={m.assistant_draft_access()}>
						{m.assistant_draft_access_yours()}
					</mm-description>
				</mm-description-list>

				{#if unsaved}
					<p class="holds">
						<mm-icon name="warning" aria-hidden="true"></mm-icon>
						<span>{m.assistant_draft_unsaved({ why: visible(unsaved) })}</span>
					</p>
				{/if}
				{#if waitsFor.length}
					<p class="holds">
						<mm-icon name="pause" aria-hidden="true"></mm-icon>
						<span>
							{m.assistant_draft_switch_on({
								count: waitsForNames.length,
								tools: andList(waitsForNames)
							})}
							{#each waitsFor as group (group.source)}
								·
								<mm-link href={pipelineHref(group.items[0].pipeline_id)}>
									{visible(group.source)}
								</mm-link>
							{/each}
						</span>
					</p>
				{/if}
				{#if notes.length}
					<div class="notes">
						<span class="notes-term">{m.agents_part_dropped()}</span>
						{#each notes as line (line)}<div>{line}</div>{/each}
					</div>
				{/if}
				{#if !model}
					<p class="holds">
						<mm-icon name="warning" aria-hidden="true"></mm-icon>
						<span>{m.assistant_draft_no_model()}</span>
					</p>
				{/if}

				<mm-disclosure
					summary={m.assistant_change_details()}
					flush
					open={detailsOpen}
					onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (detailsOpen = e.detail.open)}
				>
					<div class="more" tabindex="-1" bind:this={more}>
						<mm-description-list>
							<mm-description term={m.agents_part_what()}>
								<LongText text={proposal.prompt} limit={1000} />
							</mm-description>
							{#each startsDetails(draft) as row (row.term)}
								<mm-description term={row.term}>{visible(row.value)}</mm-description>
							{/each}
							<mm-description term={m.agents_steps_looks()}>
								<div class="lines">
									{#each reads as group (group.source)}
										<div>
											{visible(group.source)}: {group.items
												.map((b) => visible(b.title || b.action))
												.join(', ')}
										</div>
									{/each}
									<div>
										{draft.sources.length
											? m.agents_tools_marmot_sources({
													sources: draft.sources.map(visible).join(', ')
												})
											: m.agents_tools_marmot()}
									</div>
								</div>
							</mm-description>
							{#if writes.length}
								<mm-description term={m.agents_steps_may()}>
									<div class="lines">
										{#each writes as binding (`${binding.source}/${binding.action}`)}
											<div>
												{visible(
													[
														m.assistant_draft_tool_on({
															tool: binding.title || binding.action,
															source: binding.source
														}),
														scopeWords(binding, alertStarted(draft)),
														asksWords([binding]) ||
															(isDelivery(binding)
																? m.agents_steps_posts_freely()
																: m.agents_approvals_none())
													]
														.filter(Boolean)
														.join(' · ')
												)}
											</div>
										{/each}
									</div>
								</mm-description>
							{/if}
							<mm-description term={m.assistant_draft_access()}>
								{m.agents_access_yours()}
							</mm-description>
							{#if waitsFor.length}
								<mm-description term={m.assistant_draft_switch_term()}>
									{m.agents_switch_body_saved()}
								</mm-description>
							{/if}
							<mm-description term={m.agents_reports_label()}>
								{reportsTo ? visible(reportsTo) : m.assistant_draft_you()}
							</mm-description>
							{#if model}
								<mm-description term={m.agents_model_label()}>{visible(model)}</mm-description>
							{/if}
							{#if proposal.assumptions.length}
								<mm-description term={m.agents_part_assumed()}>
									<div class="lines">
										{#each proposal.assumptions as line (line)}<div>{visible(line)}</div>{/each}
									</div>
								</mm-description>
							{/if}
						</mm-description-list>
					</div>
				</mm-disclosure>
			</div>
		{/if}
		{#if refused}
			<mm-callout slot="meta" tone="warning" compact urgent>{visible(refused)}</mm-callout>
		{/if}
		{#if stands === 'open'}
			{#if channel}
				<div slot="meta" class="audience">
					<mm-text variant="dense">
						{m.agents_reports_audience({ channel: visible(channel) })}
						{#if proposal && postsReceived(proposal.trigger, proposal.reports_to)}
							{m.agents_posts_received({ channel: visible(channel) })}
						{/if}
					</mm-text>
				</div>
			{/if}
			<!-- The element's own row has room for two buttons, so all are here in the order they matter, in words short enough for one line of the panel -->
			<div slot="meta" class="choices">
				{#if !unsaved}
					<mm-button size="sm" variant="primary" disabled={busy} onclick={() => decide('save')}>
						{doing === 'save' ? m.assistant_draft_saving() : m.common_save()}
					</mm-button>
					{#if runs}
						<mm-button size="sm" disabled={busy} onclick={() => decide('run')}>
							{doing === 'run' ? m.assistant_draft_saving() : m.agents_save_run_button()}
						</mm-button>
					{/if}
				{/if}
				{#if details.edit_url}
					<mm-button size="sm" variant={unsaved ? 'primary' : 'secondary'} href={details.edit_url}>
						{m.common_edit()}
					</mm-button>
				{/if}
				<mm-button size="sm" variant="ghost" disabled={busy} onclick={() => decide('decline')}>
					{m.assistant_change_decline()}
				</mm-button>
			</div>
		{:else if agent}
			{#if !agent.enabled}
				<mm-text slot="meta" variant="dense" block>{m.assistant_draft_paused()}</mm-text>
			{/if}
			{#if runId}
				<mm-button
					slot="meta"
					size="sm"
					icon="play-arrow"
					href={resolve('/agents/[id]/runs/[runId]', { id: agent.id, runId })}
				>
					{m.agents_see_run_button()}
				</mm-button>
			{/if}
			<mm-button
				slot="meta"
				size="sm"
				variant="secondary"
				icon="smart-toy"
				href={resolve('/agents/[id]', { id: agent.id })}
			>
				{m.assistant_draft_open_agent()}
			</mm-button>
		{:else if stands === 'lapsed' && !refused}
			<mm-text slot="meta" variant="dense" block>{m.assistant_draft_lapsed()}</mm-text>
		{/if}
	</mm-change-request>
</div>

<style>
	.audience {
		margin-block-end: var(--space-2);
	}
	/* The element sets what follows its buttons in a line with nothing between */
	mm-change-request > [slot='meta'] {
		margin-inline-end: var(--space-2);
	}
	mm-change-request > mm-text[slot='meta'] {
		margin-block-end: var(--space-2);
	}
	mm-change-request > mm-callout[slot='meta'] {
		margin: 0 0 var(--space-2);
	}
	mm-change-request.open::part(actions) {
		display: none;
	}
	.card:focus,
	.more:focus {
		outline: none;
	}
	.draft {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-3);
		overflow-wrap: anywhere;
	}
	.holds {
		display: flex;
		gap: var(--space-2);
		margin: 0;
		color: var(--mm-warning-text);
	}
	.holds mm-icon {
		--mm-icon-size: 18px;
		flex: none;
	}
	.notes {
		display: grid;
		gap: var(--space-1);
		font: var(--text-caption);
	}
	.notes-term {
		font: var(--text-label);
	}
	.lines {
		display: grid;
		gap: var(--space-1);
	}
	.choices {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-1);
	}
</style>
