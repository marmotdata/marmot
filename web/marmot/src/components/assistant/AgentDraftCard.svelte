<script lang="ts">
	import '@marmotdata/elements/change-request.js';
	import { tick } from 'svelte';
	import { resolve } from '$app/paths';
	import type { ChangeRequestState } from '@marmotdata/elements/classes/change-request.js';
	import { m } from '#lib/paraglide/messages.js';
	import { wholeDraft } from '#lib/agents/api.ts';
	import { draftFromProposal } from '#lib/agents/draft.ts';
	import { alertStarted } from '#lib/agents/steps.ts';
	import { AssistantError, type Action } from '#lib/assistant/api.ts';
	import { draftState, type DraftDetails, type DraftState } from '#lib/assistant/held.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { visible } from '#lib/changes/view.ts';
	import AgentSteps from '#components/agents/AgentSteps.svelte';
	import DraftNotes from '#components/agents/DraftNotes.svelte';
	import SwitchOnNote from '#components/agents/SwitchOnNote.svelte';
	import LongText from '#components/changes/LongText.svelte';

	// An agent Marmot drafted in chat, with what New agent shows of one before it is saved: what wakes it, what it may use, what it may change with who approves that, and whose access it uses. Nothing is saved until the person saves it here or on New agent, which Edit first opens. The words are the draft's and the server's, never the model's account of them.
	let { action }: { action: Action } = $props();

	let details = $derived((action.details ?? {}) as DraftDetails);
	let stands = $derived(draftState(action));
	let proposal = $derived(details.draft ? wholeDraft(details.draft) : null);
	let draft = $derived(proposal ? draftFromProposal(proposal) : null);
	let agent = $derived(details.agent);

	let doing = $state<'' | 'save' | 'decline'>('');
	let refused = $state('');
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
	let model = $derived(proposal?.runs_on?.name ?? '');
	let reportsTo = $derived(proposal?.reports_to?.name ?? '');

	// The button that was pressed went off while it was sent, or went away, and took the focus with it
	async function keepFocus() {
		await tick();
		const at = document.activeElement;
		if (!at || at === document.body) card?.focus({ preventScroll: true });
	}

	async function decide(what: 'save' | 'decline') {
		if (doing || assistant.running) return;
		doing = what;
		refused = '';
		try {
			await assistant.decideHeld(
				action.id,
				what === 'save',
				what === 'save' ? { version: details.version ?? '' } : undefined
			);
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
		state={SHOWN[stands]}
		busy={!!doing || assistant.running}
		approve-label={doing === 'save' ? m.assistant_draft_saving() : m.agents_save_button()}
		decline-label={m.assistant_change_decline()}
		onmm-approve={() => decide('save')}
		onmm-decline={() => decide('decline')}
	>
		{#if stands === 'open' && proposal && draft}
			<div class="draft">
				{#if proposal.summary}<LongText text={proposal.summary} />{/if}
				<AgentSteps
					readonly
					{draft}
					plugins={{}}
					alertStarted={alertStarted(draft)}
					access={m.agents_access_yours()}
				/>
				<mm-disclosure summary={m.assistant_change_details()} flush>
					<mm-description-list>
						<mm-description term={m.agents_part_what()}>
							<LongText text={proposal.prompt} limit={1000} />
						</mm-description>
						<mm-description term={m.agents_reports_label()}>
							{reportsTo ? visible(reportsTo) : m.assistant_draft_you()}
						</mm-description>
						{#if model}
							<mm-description term={m.agents_model_label()}>{visible(model)}</mm-description>
						{/if}
					</mm-description-list>
				</mm-disclosure>
				{#if proposal.questions.length}
					<div class="open">
						<mm-text variant="label" block>{m.agents_part_questions()}</mm-text>
						<ul>
							{#each proposal.questions as q (q.question)}<li>{visible(q.question)}</li>{/each}
						</ul>
					</div>
				{/if}
				<DraftNotes
					assumptions={proposal.assumptions.map(visible)}
					dropped={[
						...proposal.dropped,
						...(proposal.model_warning ? [proposal.model_warning] : [])
					].map(visible)}
				/>
				{#if !model}
					<mm-callout tone="warning" compact heading={m.assistant_draft_no_model()}></mm-callout>
				{/if}
				{#if details.saves_paused}
					<SwitchOnNote needs={proposal.needs_switching_on} paused />
				{/if}
			</div>
		{/if}
		{#if refused}
			<mm-callout slot="meta" tone="warning" compact urgent>{visible(refused)}</mm-callout>
		{/if}
		{#if stands === 'open' && details.edit_url}
			<mm-button slot="meta" size="sm" variant="secondary" href={details.edit_url}>
				{m.assistant_draft_edit()}
			</mm-button>
		{:else if agent}
			{#if !agent.enabled}
				<mm-text slot="meta" variant="dense" block>{m.assistant_draft_paused()}</mm-text>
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
	/* The element sets what follows its buttons in a line with nothing between */
	mm-change-request > [slot='meta'] {
		margin-inline-end: var(--space-2);
	}
	mm-change-request > mm-callout[slot='meta'] {
		margin: 0 0 var(--space-2);
	}
	.card:focus {
		outline: none;
	}
	.draft {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-4);
		overflow-wrap: anywhere;
	}
	.open {
		display: grid;
		gap: var(--space-1);
	}
	.open ul {
		margin: 0;
		padding-inline-start: var(--space-4);
		list-style: disc;
	}
</style>
