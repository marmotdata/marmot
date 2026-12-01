import { strict as assert } from 'node:assert';
import { test } from 'node:test';
import { halfChange, trendOf } from '../src/lib/kpiTrend.ts';

test('a rise is good or bad news depending on the metric', () => {
	assert.equal(trendOf(3, 'good'), 'good');
	assert.equal(trendOf(-3, 'good'), 'bad');
	assert.equal(trendOf(3, 'bad'), 'bad');
	assert.equal(trendOf(-3, 'bad'), 'good');
	assert.equal(trendOf(0, 'bad'), 'neutral');
	assert.equal(trendOf(undefined, 'good'), 'neutral');
});

test('halves are compared in percent, leaving the middle point of an odd series out', () => {
	assert.equal(halfChange([1, 1, 2, 2, 2, 2]), 50);
	assert.equal(halfChange([2, 2, 2, 99, 1, 1, 1]), -50);
});

test('too few points, an empty first half or no change give nothing to report', () => {
	assert.equal(halfChange([1, 2, 3]), undefined);
	assert.equal(halfChange([0, 0, 0, 5, 5, 5]), undefined);
	assert.equal(halfChange([2, 2, 2, 2, 2, 2]), undefined);
});
