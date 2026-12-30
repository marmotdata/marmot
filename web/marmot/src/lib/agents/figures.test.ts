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

test('a count or a sum has its thousands apart, and what may be an id, a code or a year is left alone', () => {
	for (const [raw, column, want] of [
		['11673', 'count', '11,673'],
		['11673', 'COUNT(*)', '11,673'],
		['-24000', 'order_total', '-24,000'],
		['11673', 'num_client', '11673'],
		['11673', 'total sets', '11,673'],
		['11673', 'TOTAL_ID', '11673'],
		['11673', 'USER_ID', '11673'],
		['11673', 'count_id', '11673'],
		['20241225', 'day', '20241225'],
		['00123', 'total', '00123'],
		['11673', undefined, '11673'],
		['1949', 'count', '1949'],
		['1300', 'set_count', '1,300'],
		['7', 'sets', '7'],
		['11673', 'sets', '11,673'],
		['11673', 'LEGO_SETS', '11,673'],
		['11673', 'number_of_clients', '11,673'],
		['1949', 'sets', '1949'],
		['11673', 'set', '11673'],
		['11673', 'ids', '11673'],
		['11673', 'user_ids', '11673'],
		['94107', 'postcodes', '94107'],
		['11673', 'order_numbers', '11673'],
		['11673', 'status', '11673'],
		['11673', 'address', '11673'],
		['11673', 'series', '11673'],
		['12026', 'years', '12026'],
		['20241225', 'days', '20241225'],
		['orders', 'name', 'orders'],
		['26000', 'parts', '26,000'],
		['11673', 'spare_parts', '11,673'],
		['11673', 'num_accounts', '11,673'],
		['11673', 'number of cards', '11,673'],
		['11673', 'account_count', '11,673'],
		['11673', 'total_accounts', '11,673'],
		['11673', 'n_users', '11,673'],
		['86400', 'duration_seconds', '86,400'],
		['11673', 'tickets', '11,673'],
		['11673', 'invoices', '11,673'],
		['11673', 'subscriptions', '11,673'],
		['11673', 'companies', '11,673'],
		['11673', 'issues', '11,673'],
		['11673', 'bookings', '11,673'],
		['11673', 'assets', '11,673'],
		['11673', 'pipelines', '11,673'],
		['11673', 'runs', '11,673']
	] as const)
		assert.equal(figureText(raw, column), want, raw);
});

test('a plural of what may be a code is as plain as its singular', () => {
	for (const [raw, singular] of [
		['4006381333931', 'ean'],
		['5411', 'mcc'],
		['94107', 'pin'],
		['9780306406157', 'isbn'],
		['36000291452', 'upc'],
		['11111111111111111', 'vin'],
		['14006381333938', 'gtin'],
		['20241225', 'yyyymmdd'],
		['40210', 'account'],
		['4111111111111111', 'card'],
		['447700900123', 'mobile'],
		['40210', 'sku'],
		['40210', 'customer_no'],
		['40210', 'thing_nobody_knows']
	])
		for (const column of [
			singular,
			`${singular}s`,
			`${singular}s`.toUpperCase(),
			`shop_${singular}s`
		])
			assert.equal(figureText(raw, column), raw, column);
	for (const column of [
		'epoch_seconds',
		'epoch',
		'unix_seconds',
		'unix_time',
		'timestamp_seconds',
		'created_seconds'
	])
		assert.equal(figureText('1798564988', column), '1798564988', column);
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
