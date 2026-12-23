import type { StatusTone } from '@marmotdata/elements/classes/status-pill.js';
import type { Change, ChangeEvent, Option } from './api.ts';
import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';

// What a change is waiting for or what became of it, in words. Every screen that shows a change reads it from here, so two of them never say different things about the same one.

/**
 * yours: the person looking may approve it. others: it waits for someone else. held: nobody can approve it now, for a reason that can be put right. unknown: it may have run and nobody can say. cancelled: whoever asked for it took it back.
 */
export type Phase =
	| 'yours'
	| 'others'
	| 'held'
	| 'running'
	| 'done'
	| 'undone'
	| 'failed'
	| 'unknown'
	| 'refused'
	| 'stale'
	| 'declined'
	| 'cancelled'
	| 'expired';

// The answers to an approval that are about who is asking rather than about the change
const FOR_OTHERS = new Set(['not_allowed', 'already_approved', 'not_signed_in']);

export function isOpen(change: Pick<Change, 'status'>): boolean {
	return change.status === 'pending' || change.status === 'approving';
}

/** Whether nothing but a runner that is still starting stands in the way of an approval, which passes by itself. */
export const isStarting = (change: Pick<Change, 'can'>): boolean =>
	change.can.approve.code === 'starting';

/** What an account is called in the log: user:alice is alice, and marmot is Marmot itself. */
export function actorName(actor: string | undefined): string {
	if (!actor) return '';
	if (actor === 'marmot') return m.changes_actor_marmot();
	return actor.replace(/^(user|service_account|team):/, '');
}

/** Who asked for the change: the person who asked for an undo, and otherwise who it was made as. */
export function askerName(
	change: Pick<Change, 'undo_of' | 'undo_asked_by'> & { run_as?: { name: string } }
): string {
	if (change.undo_of) return visible(change.undo_asked_by || m.changes_asked_by_someone());
	return visible(change.run_as?.name ?? '');
}

/** Whether someone asked for the change themselves. */
export function askedBy(
	change: Pick<Change, 'undo_of' | 'undo_asked_by_id' | 'run_as'>,
	userId: string | null | undefined
): boolean {
	return !!userId && (change.undo_of ? change.undo_asked_by_id : change.run_as.id) === userId;
}

/** The people who could approve the change when it was last planned, by username, as the log has them. */
export function mayApprove(events: ChangeEvent[]): string[] {
	return whenPlanned(events)
		.map((a) => (typeof a === 'string' ? a : (a?.username ?? '')))
		.filter(Boolean);
}

/** Whether someone was one of them. */
export function couldApprove(events: ChangeEvent[], userId: string | null): boolean {
	return !!userId && whenPlanned(events).some((a) => typeof a !== 'string' && a?.id === userId);
}

function whenPlanned(events: ChangeEvent[]): (string | { id?: string; username?: string })[] {
	const planned = events.findLast((e) => Array.isArray(e.detail?.may_approve));
	return (planned?.detail?.may_approve ?? []) as (string | { id?: string; username?: string })[];
}

export function phaseOf(change: Change, now = Date.now()): Phase {
	switch (change.status) {
		case 'executing':
			return 'running';
		case 'succeeded':
			return 'done';
		case 'undone':
			return 'undone';
		case 'failed':
			return change.outcome_unknown ? 'unknown' : 'failed';
		case 'refused':
			return 'refused';
		case 'stale':
			return 'stale';
		case 'rejected':
			return change.cancelled ? 'cancelled' : 'declined';
		case 'expired':
			return 'expired';
	}
	if (new Date(change.expires_at).getTime() <= now) return 'expired';
	if (change.can.approve.allowed) return 'yours';
	return FOR_OTHERS.has(change.can.approve.code ?? '') ? 'others' : 'held';
}

/** What stands over a plan's warnings: a word to check them only for someone who can approve the change now. */
export function warningsHeading(phase: Phase): string {
	return phase === 'yours' ? m.changes_warnings() : m.changes_warnings_after();
}

/** The line above a change that was undone. Unlike a change to Marmot itself, someone other than the reader may have undone it. */
export function undoneKicker(change: Pick<Change, 'risk'>): string {
	return change.risk >= 3 ? m.changes_kicker_undone_removal() : m.changes_kicker_undone();
}

/** The values a change's card shows: what it did once it ran, back to what they were when it was undone, and otherwise what it would do. */
export function shownValues(
	change: Pick<Change, 'plan' | 'result'>,
	phase: Phase
): Change['plan'] | Change['result'] {
	if (phase === 'done') return change.result ?? change.plan;
	const did = change.result ?? change.plan;
	if (phase !== 'undone' || !did) return change.plan;
	// A plugin's diff reads one way only, so it stays where there are no values to turn round
	if (did.before === undefined && did.after === undefined) return change.plan;
	return { ...did, before: did.after, after: did.before, diff: undefined };
}

export interface Pill {
	label: string;
	status: StatusTone;
	icon?: string;
}

export function pillOf(phase: Phase, change?: Pick<Change, 'approvals'>): Pill {
	switch (phase) {
		case 'yours':
			return { label: m.changes_state_yours(), status: 'warning' };
		case 'others':
			return {
				label: change?.approvals.length ? m.changes_state_partly() : m.changes_state_others(),
				status: 'info'
			};
		case 'held':
			return { label: m.changes_state_held(), status: 'warning', icon: 'pause' };
		case 'running':
			return { label: m.changes_state_running(), status: 'info' };
		case 'done':
			return { label: m.changes_state_done(), status: 'success' };
		case 'undone':
			return { label: m.changes_state_undone(), status: 'neutral', icon: 'undo' };
		case 'failed':
			return { label: m.changes_state_failed(), status: 'danger' };
		case 'unknown':
			return { label: m.changes_state_unknown(), status: 'warning' };
		case 'refused':
			return { label: m.changes_state_refused(), status: 'danger' };
		case 'stale':
			return { label: m.changes_state_stale(), status: 'warning' };
		case 'declined':
			return { label: m.changes_state_declined(), status: 'neutral' };
		case 'cancelled':
			return { label: m.changes_state_cancelled(), status: 'neutral' };
		case 'expired':
			return { label: m.changes_state_expired(), status: 'neutral' };
	}
}

/** What a tool can do at worst, in words. */
export function riskWords(risk: number): string {
	switch (risk) {
		case 0:
			return m.changes_risk_read();
		case 1:
			return m.changes_risk_bounded();
		case 2:
			return m.changes_risk_costly();
		default:
			return m.changes_risk_destructive();
	}
}

export function undoWords(reversibility: string): string {
	switch (reversibility) {
		case 'reversible':
			return m.changes_undo_reversible();
		case 'self_healing':
			return m.changes_undo_self_healing();
		case 'irreversible':
			return m.changes_undo_irreversible();
		default:
			return '';
	}
}

/** The risk and whether it can be taken back, such as "Small change. It can be undone". A tool that only reads has nothing to undo. */
export function riskLine(tool: { risk: number; reversibility: string }): string {
	return [riskWords(tool.risk), undoWords(tool.reversibility)].filter(Boolean).join(' · ');
}

export const needs = (option: Option, what: 'recent_sign_in' | 'confirm_name'): boolean =>
	option.allowed && (option.needs ?? []).includes(what);

/** Who can approve a change, as names. Empty when the API names nobody, and then the pipeline's owner and administrators can. */
export function approverNames(change: Pick<Change, 'approvers'>): string[] {
	return change.approvers.map((a) => a.name ?? '').filter(Boolean);
}

/** A value as it is shown: text as it is, anything else as JSON. */
export function valueText(value: unknown): string {
	return typeof value === 'string' ? value : (JSON.stringify(value) ?? '');
}

export interface FieldChange {
	field: string;
	before?: string;
	after?: string;
}

const isRecord = (v: unknown): v is Record<string, unknown> =>
	typeof v === 'object' && v !== null && !Array.isArray(v);
const absent = (v: unknown) => v === undefined || v === null;

/** The fields that differ between two states, or null when they are not both objects and have to be shown whole. A state that is missing counts as an object without fields. */
export function fieldChanges(before: unknown, after: unknown): FieldChange[] | null {
	if (absent(before) && absent(after)) return [];
	if (!(isRecord(before) || absent(before)) || !(isRecord(after) || absent(after))) return null;
	const was = (before ?? {}) as Record<string, unknown>;
	const is = (after ?? {}) as Record<string, unknown>;
	return [...new Set([...Object.keys(was), ...Object.keys(is)])]
		.filter((k) => JSON.stringify(was[k]) !== JSON.stringify(is[k]))
		.map((field) => ({
			field,
			before: field in was ? valueText(was[field]) : undefined,
			after: field in is ? valueText(is[field]) : undefined
		}));
}

// Characters that take no room or turn the text around them, less the joiners and selectors that ordinary words and emoji need, which are one at a time or a joiner after the emoji selector
const UNSEEN =
	/\u034F|\u17B4|\u17B5|[\u00AD\u061C\u115F\u1160\u180E\u200B\u200E\u200F\u202A-\u202E\u2060-\u206F\u2800\u3164\uFEFF\uFFA0]|[\u{E0000}-\u{E0FFF}]|(?<=\u200C|\u200D|[\uFE00-\uFE0E])(?:\u200C|\u200D|[\uFE00-\uFE0F])|(?<=\uFE0F)(?:\u200C|[\uFE00-\uFE0F])/gu;

const codePoint = (c: string) =>
	(c.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, '0');

/** Text from a plugin, a model or a person with the characters nobody would see written out, such as [U+200B], so two names that differ look different. */
export function visible(text: string): string {
	return text.replace(UNSEEN, (c) => `[U+${codePoint(c)}]`);
}

/** Exactly what was sent, as JSON, with unseen characters as JSON escapes so the text stays the same value. */
export function exactJson(value: unknown): string {
	return (JSON.stringify(value, null, 2) ?? '').replace(UNSEEN, (c) =>
		[...Array(c.length).keys()]
			.map((i) => `\\u${c.charCodeAt(i).toString(16).padStart(4, '0')}`)
			.join('')
	);
}

/** How long until a time, in words such as "in 3 hours". */
export function until(iso: string, now = Date.now()): string {
	const mins = Math.max(1, Math.round((new Date(iso).getTime() - now) / 60_000));
	const rtf = new Intl.RelativeTimeFormat(getLocale(), { numeric: 'always' });
	if (mins < 60) return rtf.format(mins, 'minute');
	if (mins < 48 * 60) return rtf.format(Math.round(mins / 60), 'hour');
	return rtf.format(Math.round(mins / 1440), 'day');
}

/** The tool as its plugin titled it, or its name on a change from before titles were kept. */
export const toolName = (change: Pick<Change, 'action' | 'tool_title'>): string =>
	visible(change.tool_title || change.action);

const LONG_TITLE = 160;

/** A change's name where there is a line for it: what it does, or its tool when that would run on. The page of a change shows the whole of it below. */
export function changeTitle(
	change: Pick<Change, 'summary' | 'action' | 'tool_title' | 'source'>
): string {
	return hasLongSummary(change) || !change.summary
		? m.changes_heading_tool({ tool: toolName(change), pipeline: visible(change.source) })
		: visible(change.summary);
}

export const hasLongSummary = (change: Pick<Change, 'summary'>): boolean =>
	change.summary.length > LONG_TITLE;
