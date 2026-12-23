<script lang="ts">
	import '@marmotdata/elements/change-request.js';
	import '@marmotdata/elements/code-sample.js';
	import type { ChangeRequestState } from '@marmotdata/elements/classes/change-request.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { Action, ActionStatus } from '#lib/assistant/api.ts';
	import LongText from '#components/changes/LongText.svelte';
	import { changeKicker, changeTitle } from '#lib/assistant/changeCard.ts';

	// A change Marmot asks to make: a sentence saying what changes, a quiet line per field with its value before and after, and the buttons. The words come from the server, built from the request itself, and the exact request that runs is one click away under Details. The model's own reason is never shown.
	let {
		action,
		busy = false,
		undoing = false,
		undoError = '',
		onapprove,
		ondecline,
		onundo
	}: {
		action: Action;
		busy?: boolean;
		undoing?: boolean;
		/** Why the last undo was refused, shown here rather than under a conversation that may be long. */
		undoError?: string;
		onapprove: () => void;
		ondecline: () => void;
		onundo: () => void;
	} = $props();

	// Kept in step with undoWindow in internal/core/assistant/service.go
	const UNDO_WINDOW_MS = 60 * 60 * 1000;

	const STATES: Record<ActionStatus, ChangeRequestState> = {
		pending: 'pending',
		running: 'running',
		done: 'done',
		failed: 'failed',
		rejected: 'declined',
		expired: 'expired',
		dismissed: 'dismissed',
		waiting: 'pending',
		stale: 'dismissed'
	};

	const display = $derived(action.display);
	const done = $derived(action.status === 'done' && !action.undone_at);
	const verb = $derived(
		display?.verb || (action.destructive ? m.assistant_change_delete() : m.assistant_change_apply())
	);
	const body = $derived(
		action.body === undefined || action.body === null ? '' : JSON.stringify(action.body, null, 2)
	);
	const canUndo = $derived(
		done &&
			!!action.undo &&
			!!action.decided_at &&
			Date.now() - new Date(action.decided_at).getTime() < UNDO_WINDOW_MS
	);
</script>

<mm-change-request
	kicker={changeKicker(action)}
	heading={changeTitle(action)}
	state={STATES[action.status] ?? 'dismissed'}
	destructive={action.destructive}
	{busy}
	class:own-outcome={!!action.undone_at || action.outcome_unknown || action.undo_unknown}
	approve-label={verb}
	decline-label={m.assistant_change_decline()}
	onmm-approve={onapprove}
	onmm-decline={ondecline}
>
	<div class="request">
		{#if display?.whole}
			<dl>
				{#each display.changes ?? [] as line, i (i)}
					<div>
						<dt class="field">{line.field}</dt>
						<dd><LongText text={line.after} /></dd>
					</div>
				{/each}
			</dl>
		{:else if display?.changes?.length}
			<ul>
				{#each display.changes as line, i (i)}
					<li>
						{#if line.field}<span class="field">{line.field}</span>{/if}
						{#if action.undone_at && line.before}
							<span>{line.after}</span> <span aria-hidden="true">→</span>
							<b>{line.before}</b>
						{:else if action.undone_at}
							<span>{line.after}</span>
						{:else}
							{#if line.before}<span>{line.before}</span> <span aria-hidden="true">→</span>{/if}
							<b>{line.after}</b>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
		<!-- The exact request that runs, never shortened -->
		<mm-disclosure summary={m.assistant_change_details()} flush>
			<div class="exact">
				<mm-text variant="mono-dense">{action.method} {action.path}</mm-text>
				{#if body}
					<mm-code-sample language="json" wrap code={body}></mm-code-sample>
				{/if}
			</div>
		</mm-disclosure>
	</div>
	{#if action.outcome_unknown}
		<mm-callout slot="meta" tone="warning" compact heading={m.changes_unknown()}>
			{m.changes_unknown_body()}
		</mm-callout>
	{:else if action.undo_unknown}
		<mm-callout slot="meta" tone="warning" compact heading={m.assistant_change_undo_unknown()}>
			{m.assistant_change_undo_unknown_body()}
		</mm-callout>
	{:else if action.undone_at}
		<mm-status-pill slot="meta" status="neutral" icon="undo">
			{m.assistant_change_undone()}
		</mm-status-pill>
	{:else if canUndo}
		<mm-button
			slot="meta"
			size="sm"
			variant="ghost"
			icon="undo"
			loading={undoing}
			disabled={busy}
			onclick={onundo}
		>
			{m.assistant_change_undo()}
		</mm-button>
	{/if}
	{#if undoError}
		<mm-callout slot="meta" tone="warning" compact>{undoError}</mm-callout>
	{/if}
</mm-change-request>

<style>
	/* The element has no word for a change put back or one that may have run, so the card says it and the element's own word goes */
	mm-change-request.own-outcome::part(actions) {
		display: none;
	}
	.request,
	.exact {
		display: grid;
		gap: var(--space-2);
		min-inline-size: 0;
		overflow-wrap: anywhere;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
		font: var(--text-dense);
		color: var(--mm-text-2);
	}
	dl {
		display: grid;
		gap: var(--space-1);
		margin: 0;
		font: var(--text-dense);
	}
	dt {
		display: inline;
	}
	dt::after {
		content: ' ';
	}
	dd {
		display: inline;
		margin: 0;
		color: var(--mm-text);
	}
	b {
		color: var(--mm-text);
		font-weight: 600;
	}
	.field {
		color: var(--mm-text-3);
	}
</style>
