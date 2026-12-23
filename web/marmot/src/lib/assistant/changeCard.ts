import { visible } from '#lib/changes/view.ts';
import { m } from '#lib/paraglide/messages.js';
import type { Action, ActionStatus, Message } from './api.ts';

type Words = { change: () => string; removal: () => string };

const wanted: Words = {
	change: m.assistant_change_kicker_wanted,
	removal: m.assistant_change_kicker_wanted_removal
};

const pending: Words = {
	change: m.assistant_change_kicker_pending,
	removal: m.assistant_change_kicker_pending_removal
};

const KICKERS: Record<ActionStatus, Words> = {
	pending,
	running: {
		change: m.assistant_change_kicker_running,
		removal: m.assistant_change_kicker_running_removal
	},
	done: { change: m.assistant_change_kicker_done, removal: m.assistant_change_kicker_done_removal },
	failed: {
		change: m.assistant_change_kicker_failed,
		removal: m.assistant_change_kicker_failed_removal
	},
	rejected: wanted,
	expired: wanted,
	dismissed: wanted,
	waiting: pending,
	stale: wanted
};

const UNDONE: Words = {
	change: m.assistant_change_kicker_undone,
	removal: m.assistant_change_kicker_undone_removal
};

/** The line above a change's title: what Marmot wants to do while it waits for an answer, and what became of it after. */
export function changeKicker(action: Pick<Action, 'status' | 'destructive' | 'undone_at'>): string {
	const words = action.undone_at ? UNDONE : (KICKERS[action.status] ?? wanted);
	return (action.destructive ? words.removal : words.change)();
}

/** A change's title: what it did once it ran, even when it was undone since, and otherwise what it would do. */
export function changeTitle(action: Pick<Action, 'status' | 'summary' | 'display'>): string {
	const { display } = action;
	return visible(
		(action.status === 'done' ? display?.done_title || display?.title : display?.title) ||
			action.summary
	);
}

/** The replies that speak of a change as made though it was undone after they were written, by message id, so each can say so. */
export function beforeUndo(
	messages: Pick<Message, 'id' | 'role' | 'body' | 'created_at'>[],
	actions: Record<string, Pick<Action, 'undone_at'> | undefined>
): number[] {
	const ids: number[] = [];
	let undone: number[] = [];
	for (const msg of messages) {
		if (msg.role === 'user') undone = [];
		const at = msg.role === 'action' && actions[msg.body.action_id ?? '']?.undone_at;
		if (at) undone.push(new Date(at).getTime());
		if (msg.role !== 'assistant' || !msg.body.text?.trim()) continue;
		const written = new Date(msg.created_at).getTime();
		if (undone.some((t) => t > written)) ids.push(msg.id);
	}
	return ids;
}
