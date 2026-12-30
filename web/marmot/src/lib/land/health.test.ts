import assert from 'node:assert/strict';
import { test } from 'node:test';
import { healthLine } from './health.ts';

const read_at = new Date(Date.now() - 5 * 60 * 1000).toISOString();

test('nothing reported is never called well', () => {
	const line = healthLine({ state: 'nothing_reported', read_at, total: 0 }, false);
	assert.equal(line, 'Nothing reported wrong');
});

test('what cannot be told now is said to be unknown, also beside counts', () => {
	for (const counted of [false, true])
		assert.match(
			healthLine({ state: 'not_known', read_at, total: 2 }, counted) ?? '',
			/isn't known now, last read /
		);
	assert.equal(
		healthLine({ state: 'not_known', total: 0 }, false),
		"What is wrong isn't known now"
	);
});

test('what is wrong is counted once', () => {
	const report = { state: 'wrong' as const, read_at, total: 3 };
	assert.equal(healthLine(report, false), '3 reported wrong');
	assert.equal(healthLine(report, true), undefined);
});

test('where health is not read that is said, and where it could not be found out nothing is', () => {
	assert.equal(healthLine({ state: 'not_read', total: 0 }, false), "Health isn't read here yet");
	assert.equal(healthLine(null, false), undefined);
});
