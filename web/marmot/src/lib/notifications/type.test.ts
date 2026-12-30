import assert from 'node:assert/strict';
import { test } from 'node:test';
import { drawnType } from './type.ts';

test('a pipeline that failed or was cancelled is not drawn as one that finished', () => {
	const job = (status?: string) => drawnType({ type: 'job_complete', data: { status } });
	assert.equal(job('completed'), 'job_complete');
	assert.equal(job('failed'), 'job_failed');
	assert.equal(job('cancelled'), 'job_cancelled');
	assert.equal(job(), 'job_complete');
});

test('a type the list does not know is drawn as a message from Marmot', () => {
	assert.equal(drawnType({ type: 'agent_result', data: { status: 'failed' } }), 'system');
	assert.equal(drawnType({ type: 'mention' }), 'mention');
});
