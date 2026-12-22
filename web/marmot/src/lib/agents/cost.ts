import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';

const CENT = 0.01;

/** What a run cost, as the estimate it is, such as "about $0.02". Empty when the server gives none; 0 is a model priced at nothing. */
export function costWords(usd: number | undefined): string {
	if (typeof usd !== 'number') return '';
	const money = (value: number) =>
		value.toLocaleString(getLocale(), {
			style: 'currency',
			currency: 'USD',
			currencyDisplay: 'narrowSymbol'
		});
	return usd > 0 && usd < CENT / 2
		? m.agents_run_cost_under({ amount: money(CENT) })
		: m.agents_run_cost({ amount: money(usd) });
}
