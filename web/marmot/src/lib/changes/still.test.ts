import assert from 'node:assert/strict';
import { test } from 'node:test';
import { stillness } from './still.ts';

test('a press counts only once what it lands on has stayed in its place', () => {
	let now = 1000;
	const place = stillness(() => now);
	assert.equal(place.still(), false, 'it has only just appeared');
	now += 500;
	assert.equal(place.still(), false, 'the second click of a slow double click');
	now += 200;
	assert.equal(place.still(), true);
	place.moved();
	assert.equal(place.still(), false);
	now += 700;
	assert.equal(place.still(), true);
});
