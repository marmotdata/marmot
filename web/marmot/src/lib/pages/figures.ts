import type { QueryCard } from '#lib/assistant/api.ts';
import { parseTime, unitless } from '#lib/assistant/chart.ts';
import {
	columnFormat,
	currencyCode,
	figureLabel,
	formatCell,
	readsAsFigure
} from '#lib/assistant/querycard.ts';
import { getLocale } from '#lib/paraglide/runtime.js';
import { m } from '#lib/paraglide/messages.js';
import { dateLocale } from '#lib/utils/dateLocale.ts';
import { formatDate, formatDateTime, formatWaitedFor } from '#lib/utils/format.ts';
import type { PageLink, PagePart, Was } from './api.ts';

/** A result that is one value short enough to read at a glance, as a tile shows it. Undefined for any other. */
export function figureOf(
	part: PagePart
): { label: string; value: string; was: string } | undefined {
	const card = part.result;
	if (!card || card.rows.length !== 1 || card.columns.length !== 1 || card.truncated) return;
	const raw = (card.rows[0][0] ?? '').trim();
	const shown = (text: string) =>
		formatCell(text, getLocale(), {
			column: card.columns[0],
			format: card.format ?? columnFormat([raw]),
			unit: card.unit,
			dateLocale: dateLocale()
		});
	const value = shown(raw);
	if (!value || !readsAsFigure(value)) return;
	return {
		label:
			figureLabel(unitless(card.columns[0])) ||
			figureLabel(card.columns[0]) ||
			m.assistant_query_result(),
		value,
		was: wasText(part.was, shown, value)
	};
}

/** Whether a result shows one number or one measure, which its owner can give a unit. */
export const takesUnit = (part: PagePart) =>
	!!part.result?.chart ||
	(!!figureOf(part) &&
		/^\s*[-+]?[\d.]/.test(part.result?.rows[0][0] ?? '') &&
		part.result?.format !== 'date');

/** The signs of a currency that stand for only one, as the server reads them (cleanUnit in definition.go). */
const SIGNS: Record<string, string> = { '€': 'EUR', '£': 'GBP', '₹': 'INR' };

/** A part with the unit its owner is typing, as the server will show it (WithOwnUnit in columnunit.go). */
export function withUnit(part: PagePart, unit: string): PagePart {
	if (!part.result) return part;
	const format = (part.format ?? part.result.format) || undefined;
	if (unit === '%' && format === 'percent')
		return { ...part, result: { ...part.result, unit: undefined, format } };
	unit = SIGNS[unit] ?? unit;
	const keeps = unit ? !!currencyCode(unit) && format === 'currency' : format !== 'currency';
	return {
		...part,
		result: { ...part.result, unit: unit || undefined, format: keeps ? format : undefined }
	};
}

/** What a figure was before the last refresh and when that was read, such as "was 295 on 17 Dec". Empty when it reads the same as now. */
export function wasText(was: Was | undefined, shown: (raw: string) => string, now: string): string {
	if (!was || shown(was.value) === now) return '';
	const at = new Date(was.read_at);
	const today = new Date();
	const value = shown(was.value);
	if (at.toDateString() === today.toDateString())
		return m.pages_was_at({
			value,
			time: at.toLocaleTimeString(dateLocale(), { hour: '2-digit', minute: '2-digit' })
		});
	return m.pages_was({
		value,
		day: at.toLocaleDateString(dateLocale(), {
			day: 'numeric',
			month: 'short',
			year: at.getFullYear() === today.getFullYear() ? undefined : 'numeric'
		})
	});
}

/** When figures were read, with how long ago that is once it is a day or more: a date alone reads as today's to someone in a hurry. */
export function readOn(at: string): string {
	const when = formatDateTime(at);
	return Date.now() - new Date(at).getTime() >= 24 * 60 * 60 * 1000
		? m.pages_read_ago({ when, age: formatWaitedFor(at) })
		: when;
}

/** When a page's link ends and how often it was opened. */
export function linkState(link: PageLink): string {
	const when = formatDate(link.ends_at);
	return link.openings
		? m.pages_link_state({ when, count: link.openings })
		: m.pages_link_state_unopened({ when });
}

export type Block =
	| { kind: 'words'; at: number; part: PagePart }
	| {
			kind: 'figures';
			at: number;
			tiles: { label: string; value: string; was: string; card: QueryCard }[];
	  }
	| { kind: 'result'; at: number; part: PagePart & { result: QueryCard } };

/** A page's parts as they are laid out: single values that follow each other share a row. */
export function blocksOf(parts: PagePart[]): Block[] {
	const out: Block[] = [];
	parts.forEach((part, at) => {
		if (part.kind === 'words' || !part.result) {
			out.push({ kind: 'words', at, part });
			return;
		}
		const figure = figureOf(part);
		if (!figure) {
			out.push({ kind: 'result', at, part: { ...part, result: part.result } });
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
