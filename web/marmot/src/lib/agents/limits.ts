import { m } from '#lib/paraglide/messages.js';
import { formatNumber } from '#lib/utils/format.ts';
import { LIMIT_KEYS, type AgentLimits, type LimitKey } from './api.ts';
import { limitLabel } from './format.ts';
import { durationWords } from './summary.ts';

function amount(key: LimitKey, value: number): string {
	if (key !== 'timeout_seconds') return formatNumber(value);
	// Rounding a limit to the minute would state one the agent does not have
	return value % 60 === 0
		? durationWords(value)
		: m.agents_duration_seconds({ count: value, formatted: formatNumber(value) });
}

/** What one run of an agent may use, each as its name and amount: "Steps: 25". A limit the server does not give is left out. */
export function limitsInWords(limits: AgentLimits | undefined): string[] {
	return LIMIT_KEYS.flatMap((key) => {
		const value = limits?.[key];
		return value ? [`${limitLabel(key)}: ${amount(key, value)}`] : [];
	});
}
