import { m } from '#lib/paraglide/messages.js';
import { getLocale } from '#lib/paraglide/runtime.js';
import { formatList } from '#lib/utils/format.ts';
import { cronFor, type DraftEvent, type AgentDraft } from './draft';
import { anyInstanceLabel, eventSentence, sourceName } from './events';
import { formatUtc, fromUtcInput, scheduleInWords } from './format';
import type { Concurrency } from './api';

// An agent's choices said back, for the foot of the When step and the steps of an agent's review. Each is a label and a short value rather than one long sentence: a value is a fixed message with at most the person's own choice put in, so every part translates on its own and no sentence has to be built from parts.

/** One line of a summary. */
export interface SummaryRow {
	term: string;
	value: string;
}

/** "A or B", in the locale's words. */
export function formatAlternatives(items: string[]): string {
	try {
		return new Intl.ListFormat(getLocale(), { style: 'long', type: 'disjunction' }).format(items);
	} catch {
		return items.join(', ');
	}
}

/** A duration in words: "30 minutes", "1 hour", "1 day". */
export function durationWords(seconds: number): string {
	if (seconds > 0 && seconds % 86400 === 0) {
		const count = seconds / 86400;
		return m.agents_duration_days({ count, formatted: String(count) });
	}
	if (seconds > 0 && seconds % 3600 === 0) {
		const count = seconds / 3600;
		return m.agents_duration_hours({ count, formatted: String(count) });
	}
	const count = Math.max(1, Math.round(seconds / 60));
	return m.agents_duration_minutes({ count, formatted: String(count) });
}

export function concurrencyWords(concurrency: Concurrency): string {
	switch (concurrency) {
		case 'queue':
			return m.agents_concurrency_queue();
		case 'ignore':
			return m.agents_concurrency_ignore();
		default:
			return m.agents_concurrency_coalesce();
	}
}

/** The events a trigger waits for, as sentences. */
export function eventsWords(on: DraftEvent): string {
	if (!on.events.length) return m.agents_sum_no_events();
	return formatAlternatives(on.events.map((e) => eventSentence(e)));
}

/** Where the events come from, and which of the source's instances. */
export function fromWords(on: DraftEvent): string {
	const name = sourceName(on.kind, on.plugin);
	if (on.kind !== 'plugin' && on.kind !== 'alert') return name;
	const which = on.sources.length ? formatList(on.sources) : anyInstanceLabel(on.kind, on.plugin);
	return m.agents_sum_from({ source: name, which });
}

/** The narrowing a trigger applies, as a list of short phrases, or empty when it has none. */
export function onlyWords(on: DraftEvent): string {
	const parts: string[] = [];
	if (on.namespaces.length)
		parts.push(m.agents_sum_only_namespaces({ values: formatList(on.namespaces) }));
	if (on.kinds.length) parts.push(m.agents_sum_only_kinds({ values: formatList(on.kinds) }));
	if (on.namePrefix.trim()) parts.push(m.agents_sum_only_name({ prefix: on.namePrefix.trim() }));
	if (on.severities.length)
		parts.push(m.agents_sum_only_severity({ values: formatList(on.severities) }));
	if (on.matchers.length)
		parts.push(
			m.agents_sum_only_labels({
				values: on.matchers.map((x) => `${x.name}${x.op}${x.value}`).join(', ')
			})
		);
	if (on.assetTypes.length)
		parts.push(m.agents_sum_only_asset_types({ values: formatList(on.assetTypes) }));
	if (on.providers.length)
		parts.push(m.agents_sum_only_providers({ values: formatList(on.providers) }));
	if (on.pipelines.length)
		parts.push(m.agents_sum_only_pipelines({ values: formatList(on.pipelines) }));
	if (on.result === 'succeeded') parts.push(m.agents_result_succeeded());
	if (on.result === 'failed') parts.push(m.agents_result_failed());
	return parts.join(' · ');
}

export function repeatWords(draft: AgentDraft): string {
	return draft.repeat === 'after_cooldown'
		? m.agents_repeat_after({ duration: durationWords(Number(draft.cooldown) || 0) })
		: m.agents_repeat_every_time();
}

/** When the agent runs, as one short value. */
export function whenPhrase(draft: AgentDraft): string {
	switch (draft.when) {
		case 'manual':
			return m.agents_when_manual();
		case 'schedule': {
			if (draft.scheduleKind === 'once') {
				const at = fromUtcInput(draft.runAt);
				return at ? m.agents_sum_once_at({ date: formatUtc(at) }) : m.agents_sum_once();
			}
			try {
				return scheduleInWords(cronFor(draft));
			} catch {
				return m.agents_when_schedule();
			}
		}
		default:
			if (!draft.on.kind) return m.agents_when_event();
			return m.agents_sum_event({ what: eventsWords(draft.on), from: fromWords(draft.on) });
	}
}

/** The trigger as label and value rows, for the foot of the When step and the Check step. */
export function whenRows(draft: AgentDraft): SummaryRow[] {
	if (draft.when !== 'event' || !draft.on.kind)
		return [{ term: m.agents_sum_term_starts(), value: whenPhrase(draft) }];
	const rows: SummaryRow[] = [
		{ term: m.agents_sum_term_starts_when(), value: eventsWords(draft.on) },
		{ term: m.agents_sum_term_from(), value: fromWords(draft.on) }
	];
	const only = onlyWords(draft.on);
	if (only) rows.push({ term: m.agents_sum_term_only(), value: only });
	rows.push(
		{ term: m.agents_sum_term_again(), value: repeatWords(draft) },
		{ term: m.agents_sum_term_running(), value: concurrencyWords(draft.concurrency) }
	);
	return rows;
}
