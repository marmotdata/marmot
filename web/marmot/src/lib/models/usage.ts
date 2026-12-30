import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { formatRowCount } from '#lib/dataquery/format.ts';
import type { UsageTotal } from './api.ts';

const CENT = 0.01;

export const money = (usd: number) =>
	usd.toLocaleString(getLocale(), {
		style: 'currency',
		currency: 'USD',
		currencyDisplay: 'narrowSymbol'
	});

export const usedTokens = (t: UsageTotal) => t.input_tokens + t.output_tokens;

export const tokenWords = (t: UsageTotal) =>
	m.models_usage_tokens({ count: formatRowCount(usedTokens(t)) });

/** What the calls cost, as far as it is known: a cost nobody knows is said to be unknown. Empty for models that cost nothing, such as your own, as on a run. long also says how much of it has no price. */
export function costWords(t: UsageTotal, long = false): string {
	if (!t.calls) return '';
	if (t.cost_usd == null) return m.models_cost_unknown();
	const partly = t.unpriced_tokens > 0 || t.cost_status === 'unknown';
	if (!t.cost_usd) return partly ? m.models_cost_unknown() : '';
	const small = t.cost_usd < CENT / 2;
	const amount = small ? m.models_cost_under({ amount: money(CENT) }) : money(t.cost_usd);
	if (t.unpriced_tokens > 0 && long)
		return m.models_cost_plus({ amount, tokens: formatRowCount(t.unpriced_tokens) });
	// Less than a cent and more on top: no amount says it
	if (small && !long && partly) return m.models_cost_unknown();
	if (partly) return m.models_cost_part({ amount });
	return t.cost_status === 'estimated' && !small ? m.models_cost_about({ amount }) : amount;
}

/** The last count months, newest first, as the server names them (2026-12). They are in UTC, as the server counts. */
export function lastMonths(count: number, now = new Date()): string[] {
	return Array.from({ length: count }, (_, back) =>
		new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - back)).toISOString().slice(0, 7)
	);
}

/** The month before (-1) or after (1). */
export const monthBeside = (month: string, by: number) =>
	new Date(Date.UTC(Number(month.slice(0, 4)), Number(month.slice(5)) - 1 + by))
		.toISOString()
		.slice(0, 7);

export const monthName = (month: string) =>
	new Date(`${month}-01T00:00:00Z`).toLocaleDateString(getLocale(), {
		month: 'long',
		year: 'numeric',
		timeZone: 'UTC'
	});
