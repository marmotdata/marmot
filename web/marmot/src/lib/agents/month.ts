import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { costWords, money } from '#lib/models/usage.ts';
import type { Agent, AgentMonth } from './api.ts';

// What an agent spent on models this month and what its monthly limit does, in words.

/** The month's spend against the limit, such as "$1.20 of $5.00". A cost nobody knows is said to be unknown. Empty when there is neither. */
export function spentWords(agent: Pick<Agent, 'month' | 'monthly_budget_usd'>): string {
	const { month, monthly_budget_usd: limit } = agent;
	if (!month) return '';
	if (limit == null) return costWords(month, true);
	const spent = costWords(month) || money(0);
	if (spent === m.models_cost_unknown()) return m.agents_month_unknown_of({ limit: money(limit) });
	return m.agents_month_of({ spent, limit: money(limit) });
}

/** One model of the month: its name, and what it did unless that was the work itself. */
export function modelOfMonth(used: AgentMonth['models'][number]): string {
	const { name } = used;
	if (used.slot === 'planning') return m.agents_month_slot_planning({ name });
	if (used.slot === 'fallback') return m.agents_month_slot_fallback({ name });
	return used.slot === 'sensitive' ? m.agents_month_slot_sensitive({ name }) : name;
}

/** Until when the monthly limit pauses the agent, or empty while it may run. One whose only time comes before that runs then. */
export function limitReached(
	agent: Pick<Agent, 'limit_reached_until' | 'next_run_at' | 'trigger' | 'last_run'>
): string {
	const { limit_reached_until: until, next_run_at: next, trigger, last_run: last } = agent;
	if (!until) return '';
	const waits =
		trigger?.type === 'once' &&
		(last?.status === 'pending' || (!!next && new Date(next) < new Date(until)));
	return (waits ? m.agents_limit_paused_once : m.agents_limit_paused)({
		date: new Date(until).toLocaleDateString(getLocale(), {
			day: 'numeric',
			month: 'long',
			timeZone: 'UTC'
		})
	});
}
