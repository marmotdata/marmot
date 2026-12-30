/**
 * Holds the query card's rounding (src/lib/assistant/querycard.ts) to the cases the server's rounding of the figures the
 * model reads is held to too (internal/core/assistant/testdata/figures.json), so the card and the answer never tell
 * different figures. Part of `pnpm run lint`; Node runs the TypeScript directly.
 *
 *   node scripts/test-figures.mjs
 */

import { readFileSync } from 'fs';
import { dirname, join } from 'path';
import { fileURLToPath } from 'url';
import {
	cardCellFormat,
	columnFormat,
	CURRENCIES,
	formatCell,
	readsAsFigure,
	roundFigure
} from '../src/lib/assistant/querycard.ts';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const spec = JSON.parse(
	readFileSync(join(root, '..', '..', 'internal/core/assistant/testdata/figures.json'), 'utf8')
);

/** A number with a signed exponent, as querycard.ts and the server read one */
const NUMERIC = /^[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]\d+)?$/;

let failed = 0;
for (const { raw, scale, value } of spec.cases) {
	let got;
	if (/^[-+]?\d+$/.test(raw)) {
		// A whole number is exact: the card groups its digits and changes none
		got = formatCell(raw, 'en', { column: 'n' }).replaceAll(',', '');
	} else if (NUMERIC.test(raw)) {
		const n = roundFigure(Number(raw), scale);
		got = n === Number(value) ? value : String(n);
	} else {
		// Anything else is text, shown as written
		got = formatCell(raw, 'en', { column: 'n' });
	}
	if (got !== value) {
		console.error(`roundFigure(${raw}, ${scale}) = ${got}, want ${value}`);
		failed++;
	}
}
// A column of days, as ClickHouse hands a Date over at midnight UTC, reads as dates; a column with a time of day in it, or anything else, does not
for (const [cells, want] of [
	[['2026-12-04T00:00:00Z', '2026-12-05T00:00:00Z'], 'date'],
	[['2026-12-04', '', '2026-12-05 00:00:00'], 'date'],
	[['2026-12-04T00:00:00Z', '2026-12-05T13:00:00Z'], undefined],
	[['0.89', '0.83'], undefined],
	[['', ''], undefined]
]) {
	if (columnFormat(cells) !== want) {
		console.error(`columnFormat(${JSON.stringify(cells)}) = ${columnFormat(cells)}, want ${want}`);
		failed++;
	}
}
for (const [text, want] of [
	['£1,234,567,890.12', true],
	['10 Mar 2026', true],
	['Compost', true],
	['Collected from the old glasshouse by the north gate', false]
]) {
	if (readsAsFigure(text) !== want) {
		console.error(`readsAsFigure(${text}) = ${!want}, want ${want}`);
		failed++;
	}
}
const day = formatCell('2026-12-04T00:00:00Z', 'en', { column: 'date', format: 'date' });
if (day !== 'Dec 4, 2026') {
	console.error(`a day in a date column reads ${day}, want Dec 4, 2026`);
	failed++;
}
// Money to the cent, as the model reads it: the model's currency, a currency as its unit, or a column named as money
for (const { raw, value } of spec.money) {
	for (const opts of [
		{ column: 'total', format: 'currency', unit: 'USD' },
		{ column: 'total', unit: 'usd' },
		{ column: 'total', format: 'number', unit: 'GBP' },
		{ column: 'spend' }
	]) {
		const got = formatCell(raw, 'en', opts).replace(/[^\d.-]/g, '');
		// A whole number in a column only named as money stays whole, as the server leaves it
		const want = !opts.format && !opts.unit && /^[-+]?\d+$/.test(raw) ? raw : value;
		if (got !== want) {
			console.error(`formatCell(${raw}, ${JSON.stringify(opts)}) = ${got}, want ${want}`);
			failed++;
		}
	}
}
if (JSON.stringify(CURRENCIES) !== JSON.stringify(spec.currencies)) {
	console.error('CURRENCIES differs from figures.json');
	failed++;
}
for (const { unit, currency } of spec.units) {
	const got = formatCell('405.682', 'en', { column: 'total', unit });
	if (/\$|£|€|\d\.\d\d(?!\d)/.test(got) !== currency || (currency && /\d\.\d{3}/.test(got))) {
		console.error(`a value with unit ${unit} reads ${got}`);
		failed++;
	}
}
// Prod: unit USD drew "405.682 USD", and noise reached an axis as -9.69E-8 USD
for (const [raw, opts, want] of [
	['405.682', { column: 'total', format: 'number', unit: 'USD' }, '$405.68'],
	['-9.69e-8', { column: 'total', format: 'number', unit: 'USD' }, '$0.00'],
	['-9.69e-8', { column: 'cost_usd', compact: true }, '$0.00'],
	['-9.69e-8', { column: 'cost' }, '0.00'],
	['12400.5', { column: 'spend_usd', compact: true }, '$12.4K'],
	['12400.5', { column: 'spend_usd' }, '$12,400.50'],
	['950.25', { column: 'spend_usd', compact: true }, '$950.25'],
	['12', { column: 'total', format: 'number', unit: 'min' }, '12 min']
]) {
	const got = formatCell(raw, 'en', opts);
	if (got !== want) {
		console.error(`formatCell(${raw}, ${JSON.stringify(opts)}) = ${got}, want ${want}`);
		failed++;
	}
}
// The model's format is for the value column, the one the chart draws or the single value
const card = {
	columns: ['service', 'total', 'n'],
	format: 'currency',
	unit: 'USD',
	chart: { y: 'total' }
};
const shown = card.columns.map((_, c) =>
	formatCell(['EC2', '141.3449', '3.5'][c], 'en', cardCellFormat(card, c, []))
);
if (JSON.stringify(shown) !== JSON.stringify(['EC2', '$141.34', '3.5'])) {
	console.error(`a card's row reads ${JSON.stringify(shown)}`);
	failed++;
}
if (spec.cases.length === 0) {
	console.error('figures.json has no cases');
	failed++;
}
if (failed) process.exit(1);
console.log(`${spec.cases.length} figures round as the server rounds them`);
