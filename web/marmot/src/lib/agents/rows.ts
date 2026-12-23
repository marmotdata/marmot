import { m } from '#lib/paraglide/messages.js';
import { CATALOGUE } from './blueprints.ts';
import { eventSentence, lowerFirst } from './events.ts';
import { amountsIn } from './figures.ts';
import { excerptLine, formatAhead, isActive, outcomeBadge, type OutcomeState } from './format.ts';
import { formatNext } from './times.ts';
import type { Agent, AgentProposal, AgentRun } from './api.ts';

// What the Agents pages say about an agent, a run or a change in one row: the plugins it uses as logos, how it went as a pill, what it found as a line and when it runs next.

export * from './times.ts';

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

/** When a run happened: when it finished, started or was asked for. */
export function runAt(run: Pick<AgentRun, 'finished_at' | 'started_at' | 'created_at'>): string {
	return run.finished_at || run.started_at || run.created_at;
}

/** A run's pill. */
export function runPill(
	run: Pick<AgentRun, 'status' | 'outcome' | 'error_code' | 'waits_for_approval'>
): RowPill {
	const badge = outcomeBadge(run);
	if (badge.state === 'waiting') return { status: 'warning', label: badge.label };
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
		return last.error || outcomeBadge(last).detail || foundWords(agent);
	}
	if (!last && !agent.latest_result) return m.agents_row_not_run();
	return foundWords(agent);
}

const foundWords = (agent: Agent) => amountsIn(excerptLine(agent.latest_result?.excerpt));

/** When an agent runs next, as "Next: Tomorrow 08:00" or "Next: when an alert starts firing". Empty while paused, and the reason while its monthly limit is what pauses it. */
export function nextLine(
	agent: Pick<Agent, 'enabled' | 'trigger' | 'next_run_at' | 'limit_reached_until'>
): string {
	if (!agent.enabled) return '';
	if (agent.limit_reached_until) return m.agents_row_limit();
	if (agent.trigger?.type === 'event') {
		const first = agent.trigger.on?.events?.[0];
		if (!first) return m.agents_row_next({ when: m.agents_when_event() });
		const what = eventSentence(first, '', agent.trigger.on?.filter?.result);
		return m.agents_row_next_event({
			what: lowerFirst(what)
		});
	}
	if (agent.next_run_at) return m.agents_row_next({ when: formatNext(agent.next_run_at) });
	if (agent.trigger?.type === 'manual') return m.agents_row_when_asked();
	return '';
}

/** How long a change has left to be approved: "Expires in 3 hours". */
export function expiresLine(p: Pick<AgentProposal, 'expires_at' | 'approval_expires_at'>): string {
	const at = p.approval_expires_at || p.expires_at;
	return at ? m.agents_expires_when({ when: formatAhead(at) }) : '';
}
