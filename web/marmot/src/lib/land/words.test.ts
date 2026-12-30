import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fileOf } from './body.ts';
import { bare, company } from './testing/made.ts';
import { nameOf, readPlace, sayLevel } from './words.ts';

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

test("a person's name is a title and any other is quoted", () => {
	assert.equal(nameOf({ name: 'Orders', named_by: 'person' }), 'Orders');
	assert.equal(nameOf({ name: 'stg_legacy', named_by: 'source' }), '“stg_legacy”');
	assert.equal(nameOf({ name: 'refunds' }), 'refunds');
});
