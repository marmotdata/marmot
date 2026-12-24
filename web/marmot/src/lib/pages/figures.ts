import type { QueryCard } from '#lib/assistant/api.ts';
import { parseTime, unitless } from '#lib/assistant/chart.ts';
import { columnFormat, figureLabel, formatCell, readsAsFigure } from '#lib/assistant/querycard.ts';
import { getLocale } from '#lib/paraglide/runtime.js';
import { m } from '#lib/paraglide/messages.js';
import { dateLocale } from '#lib/utils/dateLocale.ts';
import type { PagePart } from './api.ts';

/** A result that is one value short enough to read at a glance, as a tile shows it. Undefined for any other. */
export function figureOf(
	card: QueryCard | undefined
): { label: string; value: string } | undefined {
	if (!card || card.rows.length !== 1 || card.columns.length !== 1 || card.truncated) return;
	const raw = (card.rows[0][0] ?? '').trim();
	const value = formatCell(raw, getLocale(), {
		column: card.columns[0],
		format: card.format ?? columnFormat([raw]),
		unit: card.unit,
		dateLocale: dateLocale()
	});
	if (!value || !readsAsFigure(value)) return;
	return {
		label:
			figureLabel(unitless(card.columns[0])) ||
			figureLabel(card.columns[0]) ||
			m.assistant_query_result(),
		value
	};
}

export type Block =
	| { kind: 'words'; at: number; part: PagePart }
	| { kind: 'figures'; at: number; tiles: { label: string; value: string; card: QueryCard }[] }
	| { kind: 'result'; at: number; card: QueryCard };

/** A page's parts as they are laid out: single values that follow each other share a row. */
export function blocksOf(parts: PagePart[]): Block[] {
	const out: Block[] = [];
	parts.forEach((part, at) => {
		if (part.kind === 'words' || !part.result) {
			out.push({ kind: 'words', at, part });
			return;
		}
		const figure = figureOf(part.result);
		if (!figure) {
			out.push({ kind: 'result', at, card: part.result });
			return;
		}
		const tile = { ...figure, card: part.result };
		const last = out.at(-1);
		if (last?.kind === 'figures') last.tiles.push(tile);
		else out.push({ kind: 'figures', at, tiles: [tile] });
	});
	return out;
}

/** The data sources a page's results come from, each once. */
export function sourcesOf(parts: PagePart[]): string[] {
	return [...new Set(parts.flatMap((p) => (p.result ? [p.result.source] : [])))];
}

/** The line under a result: how much it holds, a last period left off its line, what it covers and, when source is given, where it is from. */
export function resultNotes(card: QueryCard, source: string, count = ''): string {
	const notes = [count];
	const partial = card.chart?.partial;
	if (partial) {
		const clock = /^\d{4}-\d{2}-\d{2}$/.test(partial) ? undefined : '2-digit';
		notes.push(
			m.assistant_chart_partial({
				period: parseTime(partial).toLocaleString(dateLocale(), {
					day: 'numeric',
					month: 'short',
					hour: clock,
					minute: clock,
					timeZone: 'UTC'
				})
			})
		);
	}
	notes.push(card.basis ?? '');
	if (source) notes.push(m.pages_from({ source }));
	return notes
		.filter(Boolean)
		.map((n) => (/[.!?]$/.test(n) ? n : `${n}.`))
		.join(' ');
}
