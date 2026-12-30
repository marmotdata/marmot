import assert from 'node:assert/strict';
import { test } from 'node:test';
import { regularCron } from './cron.ts';

test('evenly spaced minutes and hours become steps', () => {
	for (const cron of [
		'*/5 * * * *',
		'0/5 * * * *',
		'0-59/5 * * * *',
		'0,5,10,15,20,25,30,35,40,45,50,55 * * * *'
	])
		assert.equal(regularCron(cron), '*/5 * * * *', cron);
	assert.equal(regularCron('0,30 * * * 1-5'), '*/30 * * * 1-5');
	assert.equal(regularCron('0 0/2 * * *'), '0 */2 * * *');
	assert.equal(regularCron('0 0,6,12,18 * * *'), '0 */6 * * *');
});

test('anything else stays as it is', () => {
	for (const cron of [
		'0 8 * * 1',
		'0,5 * * * *',
		'0,20,45 * * * *',
		'0,7,14 * * * *',
		'0/7 * * * *',
		'5/15 * * * *',
		'0-30/5 * * * *',
		'0 9,17 * * *',
		'@daily',
		''
	])
		assert.equal(regularCron(cron), cron);
});
