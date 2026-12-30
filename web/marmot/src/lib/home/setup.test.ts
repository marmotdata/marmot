import assert from 'node:assert/strict';
import { test } from 'node:test';
import { nextStep, sourceState } from './setup.ts';

const nothing = { types: {}, providers: {} };
const docker = { plugin_id: 'docker', last_run_status: 'succeeded' };

test('a source counts once somebody has connected it, wherever', () => {
	assert.equal(sourceState([], nothing), 'none');
	assert.equal(
		sourceState(
			[{ plugin_id: 'postgresql', created_by: 'u', last_run_status: 'running' }],
			nothing
		),
		'connected'
	);
	assert.equal(
		sourceState([{ plugin_id: 'postgresql', managed_by: 'config' }], nothing),
		'connected'
	);
	assert.equal(
		sourceState([], { types: { Table: { count: 3 } }, providers: { PostgreSQL: 3 } }),
		'connected'
	);
});

test('the Docker that Marmot was given is not yet a source', () => {
	const containers = { types: { Container: { count: 9 } }, providers: { Docker: 9 } };
	assert.equal(sourceState([docker], containers), 'none');
	assert.equal(sourceState([{ ...docker, created_by: 'u' }], containers), 'connected');
	assert.equal(
		sourceState([docker, { plugin_id: 'mysql', created_by: 'u' }], containers),
		'connected'
	);
});

test('agents and knowledge entries are no source', () => {
	assert.equal(
		sourceState([], {
			types: { Agent: { count: 2 }, Note: { count: 4 } },
			providers: { Marmot: 4 }
		}),
		'none'
	);
});

test('a source of which nothing was ever read is told apart', () => {
	const failed = { plugin_id: 'postgresql', created_by: 'u', last_run_status: 'failed' };
	assert.equal(sourceState([failed], nothing), 'failed');
	assert.equal(
		sourceState([failed], { types: { Table: { count: 3 } }, providers: { PostgreSQL: 3 } }),
		'connected'
	);
});

test('the next step is the first that is neither done nor skipped', () => {
	const done = { source: true, model: false, agent: false };
	assert.equal(nextStep(['source', 'model', 'agent'], done, []), 'model');
	assert.equal(nextStep(['source', 'model', 'agent'], done, ['model']), 'agent');
	assert.equal(nextStep(['source', 'model', 'agent'], done, ['model', 'agent']), null);
});
