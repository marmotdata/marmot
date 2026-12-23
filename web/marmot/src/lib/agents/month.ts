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

/** What to say when the limit stops the agent: until when, once it is all spent, or only that it is reached when what is left did not cover the last run's next call. Saving the agent since then may have raised it. */
export function limitReached(
	agent: Pick<Agent, 'month' | 'monthly_budget_usd' | 'last_run' | 'updated_at'>
): string {
	const until = agent.month?.over_until;
	if (until)
		return m.agents_limit_paused({
			date: new Date(until).toLocaleDateString(getLocale(), {
				day: 'numeric',
				month: 'long',
				timeZone: 'UTC'
			})
		});
	const last = agent.last_run;
	const stopped =
		agent.monthly_budget_usd != null &&
		last?.error_code === 'budget_reached' &&
		!!last.finished_at &&
		new Date(last.finished_at).toISOString().slice(0, 7) === agent.month?.month &&
		new Date(agent.updated_at) < new Date(last.finished_at);
	return stopped ? m.agents_limit_reached() : '';
}
