import { m } from '#lib/paraglide/messages.js';
import { formatAhead } from './format.ts';
import { dayAt, expiresLine } from './rows.ts';
import { approverNames } from './tools.ts';
import type { AgentProposal, WaitingProposal } from './api.ts';
import type { Change } from '#lib/changes/api.ts';
import { askerName, changeTitle, isStarting, phaseOf, worst, visible } from '#lib/changes/view.ts';

/** A change waiting for approval, by the person looking or by someone else. */
export interface NeedsItem {
	/** The change's own. */
	id: string;
	what: string;
	sub: string;
	end: string;
	/** Sooner sorts first: when a change expires. */
	urgency: number;
	/** Whether the server says the person looking may approve it. */
	yours: boolean;
}

const LATER = Number.MAX_SAFE_INTEGER;

function expiry(p: { expires_at: string; approval_expires_at?: string }): number {
	const t = new Date(p.approval_expires_at || p.expires_at).getTime();
	return Number.isNaN(t) ? LATER - 1 : t;
}

/** The risk of a change where it is high, before all else a row says. */
const danger = (c: { risk: number; path?: string; reversibility?: string }, rest: string): string =>
	[c.risk >= 3 ? worst({ ...c, reversibility: c.reversibility ?? '' }) : '', rest]
		.filter(Boolean)
		.join(' · ');

/** A change waiting for approval, as a "Needs you" row on the Agents page. */
function waitingSub(
	p: Pick<
		WaitingProposal,
		'task_name' | 'approvals' | 'approvals_required' | 'undo_of' | 'undo_asked_by'
	>
): string {
	const wants = p.undo_of
		? m.agents_needs_undo({ name: askerName(p) })
		: m.agents_needs_wants({ agent: p.task_name });
	return p.approvals_required > 1
		? `${wants}. ${m.agents_approvals_of({ have: p.approvals, need: p.approvals_required })}.`
		: wants;
}

/** A change waiting for the viewer, from the Agents overview. */
export function waitingItem(p: WaitingProposal): NeedsItem {
	return {
		id: p.id,
		what: visible(p.summary),
		sub: danger(p, waitingSub(p)),
		end: m.agents_expires_when({ when: formatAhead(p.expires_at) }),
		urgency: expiry(p),
		yours: p.can_approve
	};
}

/** A change an agent or one of its runs proposed, on that agent's or run's page. */
export function proposalItem(p: AgentProposal, from: 'agent' | 'run'): NeedsItem {
	const parts: string[] = [];
	// Undoing a change is a person's own request, though it is kept with the agent whose change it undoes
	if (p.undo_of) parts.push(m.agents_needs_undo({ name: askerName(p) }));
	else if (from === 'agent') parts.push(m.agents_needs_from_run({ when: dayAt(p.proposed_at) }));
	// Nobody can approve it for now, such as while the agent is paused, and that matters more than who will
	if (phaseOf(p) === 'held' && !isStarting(p)) parts.push(visible(p.can.approve.reason ?? ''));
	else if (p.approvals_required > 1)
		parts.push(m.agents_approvals_of({ have: p.approvals.length, need: p.approvals_required }));
	else if (p.approvers?.length)
		parts.push(m.agents_waiting_on_names({ names: approverNames(p.approvers) }));
	return {
		id: p.id,
		what: visible(p.summary),
		sub: danger(p, parts.join('. ')),
		end: expiresLine(p),
		urgency: expiry(p),
		yours: phaseOf(p) === 'yours'
	};
}

/** A change waiting for the viewer, on the page of all changes. */
export function changeItem(c: Change): NeedsItem {
	const name = !c.undo_of && c.task_name ? visible(c.task_name) : askerName(c);
	return {
		id: c.id,
		what: changeTitle(c),
		sub: danger(c, m.changes_row_about({ name, pipeline: visible(c.source) })),
		end: expiresLine(c),
		urgency: expiry(c),
		yours: true
	};
}

/** Most urgent first, by when they expire. */
export function byUrgency(items: NeedsItem[]): NeedsItem[] {
	return items
		.map((item, index) => ({ item, index }))
		.sort((a, b) => a.item.urgency - b.item.urgency || a.index - b.index)
		.map(({ item }) => item);
}
