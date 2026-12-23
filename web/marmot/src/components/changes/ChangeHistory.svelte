<script lang="ts">
	import '@marmotdata/elements/timeline.js';
	import type { TimelineState } from '@marmotdata/elements/classes/timeline.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { ChangeEvent } from '#lib/changes/api.ts';
	import { actorName, visible } from '#lib/changes/view.ts';
	import { formatStamp } from '#components/runs/pipeline.ts';
	import LongText from './LongText.svelte';

	// Everything the action log holds about one change, oldest first: who did what and when, with the reason they gave or the error that came back
	let {
		events,
		people = {},
		cancelled = false
	}: {
		events: ChangeEvent[];
		/** What people are called, by username. */
		people?: Record<string, string>;
		cancelled?: boolean;
	} = $props();

	const WORDS: Record<string, () => string> = {
		proposed: m.changes_event_proposed,
		proposal_refused: m.changes_event_proposal_refused,
		observed: m.changes_event_observed,
		observe_refused: m.changes_event_observe_refused,
		approval_opened: m.changes_event_approval_opened,
		approved: m.changes_event_approved,
		approval_refused: m.changes_event_approval_refused,
		approval_dropped: m.changes_event_approval_dropped,
		approval_window_closed: m.changes_event_window_closed,
		rejected: m.changes_event_rejected,
		executing: m.changes_event_executing,
		succeeded: m.changes_event_succeeded,
		failed: m.changes_event_failed,
		stale: m.changes_event_stale,
		refused: m.changes_event_refused,
		expired: m.changes_event_expired,
		replanned: m.changes_event_replanned,
		undo_proposed: m.changes_event_undo_proposed,
		undone: m.changes_event_undone,
		ran_without_approval: m.changes_event_ran_without_approval,
		path_refused: m.changes_event_refused,
		rule_set: m.changes_event_rule_set,
		rule_revoked: m.changes_event_rule_revoked,
		rule_applied: m.changes_event_rule_applied,
		follow_up_opened: m.changes_event_follow_up_opened,
		follow_up_done: m.changes_event_follow_up_done
	};
	// The heading says it already, and the element falls back to its own word for an empty one
	const NO_WORD = ' ';
	const BAD = new Set([
		'failed',
		'refused',
		'proposal_refused',
		'approval_refused',
		'path_refused',
		'stale'
	]);

	const text = (e: ChangeEvent, key: string): string => {
		const value = e.detail?.[key];
		return typeof value === 'string' ? value : '';
	};

	function heading(e: ChangeEvent): string {
		if (e.kind === 'failed' && text(e, 'error_code') === 'outcome_unknown')
			return m.changes_event_unknown();
		const given = e.detail?.given;
		const needed = e.detail?.needed;
		if (
			e.kind === 'approved' &&
			typeof given === 'number' &&
			typeof needed === 'number' &&
			needed > 1
		)
			return m.changes_event_approved_of({ given, needed });
		if (e.kind === 'rejected' && cancelled) return m.changes_state_cancelled();
		return WORDS[e.kind]?.() ?? visible(e.kind);
	}

	// An executing step that has been followed by its answer is over
	function state(e: ChangeEvent, i: number): TimelineState {
		if (BAD.has(e.kind)) return 'failed';
		return e.kind === 'executing' && i === events.length - 1 ? 'running' : 'done';
	}

	// approval_opened comes with the first approval at the same moment and says nothing more to a reader
	let shown = $derived(
		events.filter((e, i) => !(e.kind === 'approval_opened' && events[i + 1]?.kind === 'approved'))
	);
</script>

<mm-timeline label={m.changes_history()}>
	{#each shown as event, i (event.seq)}
		{@const said = text(event, 'error') || text(event, 'reason')}
		<mm-timeline-item
			heading={heading(event)}
			state={state(event, i + events.length - shown.length)}
			state-label={NO_WORD}
		>
			<span slot="actor" class="who">
				<bdi>{visible(people[actorName(event.actor)] ?? actorName(event.actor))}</bdi> ·
				<time datetime={event.created_at}>{formatStamp(event.created_at)}</time>
			</span>
			{#if said}<LongText text={said} />{/if}
		</mm-timeline-item>
	{/each}
</mm-timeline>

<style>
	.who {
		font: var(--text-dense);
		color: var(--mm-text-3);
	}
</style>
