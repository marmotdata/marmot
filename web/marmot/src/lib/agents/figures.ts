import { getLocale } from '#lib/paraglide/runtime.js';
import { columnScale, formatCell } from '#lib/assistant/querycard.ts';
import { cellText } from './template.ts';

// How the figures an agent found are written. A source hands over 1577.2 for £1,577.20, so a figure with one or two decimals is written with both and its thousands apart, whatever its column is called.

const CENTS = /^[-+]?\d+\.\d{1,2}$/;
const NUMBER = /^[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]\d+)?$/;

/** A whole number with four digits or more that is no year, and a column that counts or adds up, or is named for the things it counts, such as sets. Any other may hold ids, codes or days. */
const WHOLE = /^-?(?!(?:19|20)\d\d$)[1-9]\d{3,}$/;
const COUNTS =
	/^(?!.*[_ ](?:id|code|date)$)(?:(?:count|total|sum|quantity|qty)(?:$|[_( ])|.*[_ ](?:count|total|sum|quantity|qty)$)/i;
const THINGS = /[a-z]{2}(?<![siu])s$/i;
/** Plurals that name what a thing is known by or when it was, rather than how many there are, on their own or at the end of another word such as postcodes */
const NAMED_BY =
	/(?:ids|codes|keys|refs|references|numbers|nums|nos|serials|series|versions|releases|builds|names|labels|hashes|zips|phones|extensions|ports|addresses|years|quarters|months|weeks|days|dates|times|stamps|epochs)$/i;

/** One figure on its own, as a result names it, a count or a sum as tables write it. Anything that is not a number stays as it is. */
export function figureText(text: string, column?: string): string {
	if (CENTS.test(text)) return formatCell(text, getLocale(), { format: 'currency' });
	return WHOLE.test(text) &&
		(COUNTS.test(column ?? '') || (THINGS.test(column ?? '') && !NAMED_BY.test(column ?? '')))
		? formatCell(text, getLocale(), { column })
		: text;
}

/** A result table's rows as text, each column of numbers written one way: to two decimals when none of its values has more and some have any. */
export function tableText(columns: string[], rows: (unknown[] | undefined)[]): string[][] {
	const text = rows.map((row) => columns.map((_, i) => cellText(row?.[i])));
	columns.forEach((column, i) => {
		const cells = text.map((row) => row[i].trim());
		const numbers = cells.filter((c) => c !== '');
		if (!numbers.length || !numbers.every((c) => NUMBER.test(c))) return;
		const cents =
			numbers.some((c) => CENTS.test(c)) &&
			numbers.every((c) => CENTS.test(c) || /^[-+]?\d+$/.test(c));
		const scale = columnScale(cells);
		text.forEach((row, r) => {
			row[i] = formatCell(cells[r], getLocale(), {
				column,
				scale,
				format: cents ? 'currency' : undefined
			});
		});
	});
	return text;
}

// Four digits or more before a point and one or two after it, standing alone: not part of a version, an address, a date or a percentage
const IN_WORDS = /(?<![\p{L}\p{N}_.,:/@#-])\d{4,}\.\d{1,2}(?![\p{L}\p{N}_%/@-]|[.,:]\d)/gu;
// 2026.12 is more likely a release named after a month than an amount
const YEAR_MONTH = /^(?:19|20)\d\d\.(?:0?[1-9]|1[0-2])$/;

/** A line of what an agent found, with the amounts in it written as figures are. */
export function amountsIn(line: string): string {
	return line.replace(IN_WORDS, (n) => (YEAR_MONTH.test(n) ? n : figureText(n)));
}
