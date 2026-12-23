import assert from 'node:assert/strict';
import { test } from 'node:test';
import { amountsIn, figureText, tableText } from './figures.ts';

test('a figure with cents is written with both and its thousands apart', () => {
	for (const [raw, want] of [
		['1577.2', '1,577.20'],
		['48210.5', '48,210.50'],
		['-3.25', '-3.25'],
		['12', '12'],
		['0.12345', '0.12345'],
		['orders', 'orders'],
		['1,577.20', '1,577.20']
	])
		assert.equal(figureText(raw), want, raw);
});

test('each column of a table is written one way', () => {
	assert.deepEqual(
		tableText(
			['shop', 'takings', 'orders', 'shop_id', 'ratio', 'opened'],
			[
				['Leith', 1577.2, 1300, 40210, 0.12345, '2026-01-02'],
				['Hull', '900', '7', 40211, 0.5, '2026-03-04'],
				['Bath', null, 12, 40212, 1.25, '']
			]
		),
		[
			['Leith', '1,577.20', '1,300', '40210', '0.12345', '2026-01-02'],
			['Hull', '900.00', '7', '40211', '0.5', '2026-03-04'],
			['Bath', '', '12', '40212', '1.25', '']
		]
	);
});

test('a column that holds a word is left alone', () => {
	assert.deepEqual(tableText(['code'], [['1577.2'], ['n/a']]), [['1577.2'], ['n/a']]);
});

test('amounts in a sentence are written as figures, and other numbers are not touched', () => {
	for (const [line, want] of [
		['Takings were 5301.64, down from 8728.3.', 'Takings were 5,301.64, down from 8,728.30.'],
		['£12045.5 is owed', '£12,045.50 is owed'],
		['Built with 2026.12 on 10.0.14.22', 'Built with 2026.12 on 10.0.14.22'],
		['v1577.2 and 1577.2.1 and 1577.2%', 'v1577.2 and 1577.2.1 and 1577.2%'],
		['There are 24000 rows in run 14210', 'There are 24000 rows in run 14210'],
		['Already 5,301.64', 'Already 5,301.64'],
		['See a/1577.2 or 1577.25-b', 'See a/1577.2 or 1577.25-b']
	])
		assert.equal(amountsIn(line), want);
});
