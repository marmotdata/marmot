import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { CATALOGUE } from './blueprints';
import { eventSentence, pluginName } from './events';
import { excerptLine, formatAhead, isActive, outcomeBadge, type OutcomeState } from './format';
import type { Agent, AgentProposal, AgentRun, WaitingProposal } from './api';

// What the Agents pages say about an agent, a run or a change in one row: the plugins it uses as logos, how it went as a pill, what it found as a line and when it runs next. Times are UTC, as agent schedules are.

/** A row's status pill: a semantic state, or a tone with its own word for Paused. */
export interface RowPill {
	state?: OutcomeState;
	status?: 'neutral' | 'warning';
	label: string;
	live?: boolean;
}

const MAX_LOGOS = 3;

/** The plugins an agent uses, in the order it uses them: what starts it, the pipelines and query sources it touches, what it reads, what it changes. An agent that touches none of them shows the catalogue. */
export function agentProviders(agent: Pick<Agent, 'trigger' | 'actions' | 'systems'>): string[] {
	const out: string[] = [];
	const add = (p: string | undefined) => {
		if (p && !out.includes(p)) out.push(p);
	};
	const on = agent.trigger?.type === 'event' ? agent.trigger.on : undefined;
	if (on && (on.source_kind === 'plugin' || on.source_kind === 'alert')) add(on.plugin);
	for (const s of agent.systems ?? []) add(s.logo);
	const bindings = agent.actions ?? [];
	for (const b of bindings) if (!b.risk) add(b.provider);
	for (const b of bindings) if (b.risk) add(b.provider);
	return out.length ? out.slice(0, MAX_LOGOS) : [CATALOGUE];
}

function hhmm(date: Date): string {
	return date.toLocaleTimeString(getLocale(), {
		hour: '2-digit',
		minute: '2-digit',
		hourCycle: 'h23',
		timeZone: 'UTC'
	});
}

function dayOnly(date: Date): string {
	const sameYear = date.getUTCFullYear() === new Date().getUTCFullYear();
	return date.toLocaleDateString(getLocale(), {
		day: 'numeric',
		month: 'short',
		...(sameYear ? {} : { year: 'numeric' }),
		timeZone: 'UTC'
	});
}

/** Whole UTC days from today: 0 today, -1 yesterday, 1 tomorrow. */
export function daysFromToday(date: Date): number {
	const day = (d: Date) => Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate());
	return Math.round((day(date) - day(new Date())) / 86_400_000);
}

function parse(iso: string | undefined): Date | null {
	if (!iso) return null;
	const date = new Date(iso);
	return Number.isNaN(date.getTime()) ? null : date;
}

/** When something happened, as a row says it: "08:00" today, "Yesterday 16:42", then the date. */
export function formatStamp(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return hhmm(date);
	if (days === -1) return m.agents_stamp_yesterday({ time: hhmm(date) });
	return dayOnly(date);
}

/** A time to come, as a row says it: "Today 18:00", "Tomorrow 08:00", then the date and time. */
export function formatNext(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return m.agents_stamp_today({ time: hhmm(date) });
	if (days === 1) return m.agents_stamp_tomorrow({ time: hhmm(date) });
	return m.agents_stamp_on({ date: dayOnly(date), time: hhmm(date) });
}

/** A time inside a sentence: "today at 08:00", "yesterday at 16:42", "on 2 Dec at 08:00". */
export function dayAt(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return m.agents_day_today_at({ time: hhmm(date) });
	if (days === -1) return m.agents_day_yesterday_at({ time: hhmm(date) });
	return m.agents_day_on_at({ date: dayOnly(date), time: hhmm(date) });
}

/** The day a time falls on, for headings over rows: "Today", "Yesterday", then the date. */
export function dayHeading(iso: string | undefined): string {
	const date = parse(iso);
	if (!date) return '';
	const days = daysFromToday(date);
	if (days === 0) return m.agents_day_today();
	if (days === -1) return m.agents_day_yesterday();
	return dayOnly(date);
}

/** The time of day alone, for rows under a day heading. */
export function timeOfDay(iso: string | undefined): string {
	const date = parse(iso);
	return date ? hhmm(date) : '';
}

/** When a run happened: when it finished, started or was asked for. */
export function runAt(run: Pick<AgentRun, 'finished_at' | 'started_at' | 'created_at'>): string {
	return run.finished_at || run.started_at || run.created_at;
}

/** A run's pill. */
export function runPill(run: Pick<AgentRun, 'status' | 'outcome' | 'error_code'>): RowPill {
	const badge = outcomeBadge(run);
	return { state: badge.state, label: badge.label, live: badge.state === 'running' };
}

/** An agent's pill: paused, or how its last run went. Nothing for an agent that never ran. */
export function agentPill(
	agent: Pick<Agent, 'enabled' | 'disabled_reason' | 'last_run'>
): RowPill | null {
	if (!agent.enabled)
		return { status: agent.disabled_reason ? 'warning' : 'neutral', label: m.agents_paused() };
	return agent.last_run ? runPill(agent.last_run) : null;
}

/** What an agent found, as the line under its name: the step it is on while running, why it is paused, or what its last run said. */
export function foundLine(agent: Agent, step = ''): string {
	const last = agent.last_run;
	if (agent.enabled && isActive(last?.status)) return step || m.agents_working();
	if (!agent.enabled && agent.disabled_reason) return agent.disabled_reason;
	// A run after the latest result that ended without one says why
	if (last && last.status === 'failed' && last.id !== agent.latest_result?.id) {
		return last.error || outcomeBadge(last).detail || excerptLine(agent.latest_result?.excerpt);
	}
	if (!last && !agent.latest_result) return m.agents_row_not_run();
	return excerptLine(agent.latest_result?.excerpt);
}

/** When an agent runs next, as "Next: Tomorrow 08:00" or "Next: when an alert starts firing". Empty while paused. */
export function nextLine(agent: Pick<Agent, 'enabled' | 'trigger' | 'next_run_at'>): string {
	if (!agent.enabled) return '';
	if (agent.trigger?.type === 'event') {
		const first = agent.trigger.on?.events?.[0];
		if (!first) return m.agents_row_next({ when: m.agents_when_event() });
		const what = eventSentence(first);
		return m.agents_row_next_event({ what: what.charAt(0).toLowerCase() + what.slice(1) });
	}
	if (agent.next_run_at) return m.agents_row_next({ when: formatNext(agent.next_run_at) });
	if (agent.trigger?.type === 'manual') return m.agents_row_when_asked();
	return '';
}

function capitalise(text: string): string {
	return text.charAt(0).toUpperCase() + text.slice(1);
}

function listWords(items: string[]): string {
	try {
		return new Intl.ListFormat(getLocale(), { style: 'long', type: 'conjunction' }).format(items);
	} catch {
		return items.join(', ');
	}
}

/** What an agent reads and where it writes, from its tools: "Reads Kubernetes, posts to #ops". */
export function reachLine(agent: Pick<Agent, 'actions' | 'sources'>): string {
	const bindings = agent.actions ?? [];
	const name = (b: { provider?: string; source: string }) =>
		b.provider ? pluginName(b.provider) : b.source;
	const reads = [...new Set(bindings.filter((b) => !b.risk).map(name))];
	const parts: string[] = [];
	if (reads.length) parts.push(m.agents_reach_reads({ what: listWords(reads) }));
	else if (!bindings.length) parts.push(m.agents_reach_catalogue());
	// A write narrowed to chat channels says where it posts; any other says what it changes
	const channels = new Set<string>();
	const changes = new Set<string>();
	for (const b of bindings.filter((b) => b.risk)) {
		const named = Object.values(b.params ?? {})
			.flatMap((p) => p.values ?? [])
			.filter((v) => v.startsWith('#'));
		if (named.length) named.forEach((c) => channels.add(c));
		else changes.add(name(b));
	}
	if (channels.size) parts.push(m.agents_reach_posts({ where: listWords([...channels]) }));
	if (changes.size) parts.push(m.agents_reach_changes({ what: listWords([...changes]) }));
	return capitalise(parts.join(', '));
}

/** A change waiting for approval, as a "Needs you" row on the Agents page. */
export function waitingSub(
	p: Pick<WaitingProposal, 'task_name' | 'approvals' | 'approvals_required'>
): string {
	const wants = m.agents_needs_wants({ agent: p.task_name });
	return p.approvals_required > 1
		? `${wants}. ${m.agents_approvals_of({ have: p.approvals, need: p.approvals_required })}.`
		: wants;
}

/** How long a change has left to be approved: "Expires in 3 hours". */
export function expiresLine(p: Pick<AgentProposal, 'expires_at' | 'approval_expires_at'>): string {
	const at = p.approval_expires_at || p.expires_at;
	return at ? m.agents_expires_when({ when: formatAhead(at) }) : '';
}

/** Whether an agent needs a look: its last run failed or only partly did the agent, or Marmot paused it. */
export function needsAttention(
	agent: Pick<Agent, 'enabled' | 'disabled_reason' | 'last_run'>
): boolean {
	if (!agent.enabled) return !!agent.disabled_reason;
	const last = agent.last_run;
	return !!last && (last.status === 'failed' || last.outcome === 'partial');
}
