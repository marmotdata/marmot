import { getLocale } from '#lib/paraglide/runtime.js';
import { columnScale, formatCell } from '#lib/assistant/querycard.ts';
import { cellText } from './template.ts';

// How the figures an agent found are written. A source hands over 1577.2 for £1,577.20, so a figure with one or two decimals is written with both and its thousands apart, whatever its column is called.

const CENTS = /^[-+]?\d+\.\d{1,2}$/;
const NUMBER = /^[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]\d+)?$/;

/** A whole number with four digits or more that is no year */
const WHOLE = /^-?(?!(?:19|20)\d\d$)[1-9]\d{3,}$/;
/** A column that says it counts or adds up, such as order_total, num_accounts or number of cards. */
const COUNTS =
	/^(?!.*[_ ](?:id|code|date)$)(?:(?:count|total|sum|quantity|qty)(?:$|[_( ])|.*[_ ](?:count|total|sum|quantity|qty)$)|^(?:num|n|no|number)[_ ]of[_ ]|^(?:num|n)[_ ].*[a-z](?<![siu])s$/i;
/** A column named for things nobody numbers, so its figure is how many there are. Any other plural, such as eans, pins or accounts, may hold codes and stays plain: a split code misleads more than a missing separator. */
const THINGS =
	/(?:^|[_ ])(?:albums|animals|bookings|books|assets|bricks|cases|characters|children|clicks|clients|colou?rs|columns|comments|companies|contacts|customers|deaths|births|deliveries|documents|downloads|employees|errors|events|failures|files|films|followers|games|goals|hits|homes|hours|households|houses|inhabitants|installs|invoices|issues|items|jobs|kilometers|kilometres|likes|lines|members|messages|miles|minifigs|minutes|movies|orders|pages|parts|passengers|patients|payments|people|pieces|pipelines|players|plays|points|posts|products|purchases|queries|records|refunds|requests|residents|returns|reviews|rows|runs|sales|seconds|sessions|sets|shipments|shops|signups|songs|steps|stores|streams|students|subscribers|subscriptions|tables|tests|themes|tickets|tokens|tracks|transactions|trees|trips|units|users|views|visitors|visits|votes|words)$/i;
/** Seconds since a start are a time, which the column says or a figure of nine or ten digits looks like */
const TIME = /epoch|unix|timestamp/i;
const isTime = (text: string, column: string) =>
	TIME.test(column) || (/seconds$/i.test(column) && /^\d{9,10}$/.test(text));

/** One figure on its own, as a result names it, a count or a sum as tables write it. Anything that is not a number stays as it is. */
export function figureText(text: string, column?: string): string {
	if (CENTS.test(text)) return formatCell(text, getLocale(), { format: 'currency' });
	const name = column ?? '';
	const howMany = COUNTS.test(name) || (THINGS.test(name) && !isTime(text, name));
	return WHOLE.test(text) && howMany ? formatCell(text, getLocale(), { column }) : text;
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
