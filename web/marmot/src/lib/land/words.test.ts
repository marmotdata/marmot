import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileOf } from './body.ts';
import type { LandFile } from './file.ts';
import { bare, company } from './testing/made.ts';
import { readPlace, sayLevel } from './words.ts';

const words = { more: (n: number) => `${n} more`, unsorted: 'none' };
const file = fileOf(company(), '', null, words);
const first = fileOf(bare(company()), '', null, words);
const place = (name: string, of = file) => {
	const p = of.places.find((q) => q.name === name);
	assert.ok(p);
	return p;
};

test('a place says what it holds, what depends on it and what is wrong', () => {
	assert.equal(
		readPlace(file, place('Orders')),
		'Orders holds 21,790 things. 45,811 things elsewhere depend on it, most in Payments and Delivery. 45 wrong now.'
	);
});

test('nothing is claimed of what nobody read', () => {
	assert.equal(readPlace(first, place('Orders', first)), 'Orders holds 21,790 things.');
	assert.deepEqual(sayLevel(first), []);
});

test('only where dependents were read and none found does it say so', () => {
	assert.match(readPlace(file, place('tmp')), /Nothing elsewhere is known to depend on it\./);
	assert.match(readPlace(file, place('tmp')), /95% of it isn't understood yet\./);
});

test('names stand as they are, whoever gave them', () => {
	const named = {
		...first,
		places: first.places.map((p) => ({ ...p, named_by: 'source' as const }))
	};
	assert.equal(readPlace(named, place('Orders', named)), 'Orders holds 21,790 things.');
});

test('a place that only a word in names made says so once somebody is in it', () => {
	const guess = 'Marmot grouped these by the first word of their names.';
	const said = (rule: LandFile['rule'], of: LandFile) =>
		sayLevel({ ...of, rule })
			.map((p) => p.text)
			.join('');
	assert.equal(said('word', first), guess);
	assert.equal(said('word', file), `${guess} Most depends on Orders, Customers, and Payments.`);
	for (const rule of ['product', 'container'] as const) assert.equal(said(rule, first), '');
});
