import assert from 'node:assert/strict';
import { test } from 'node:test';
import { firstRead, nextStep, sourceState, TOLD_FOR, type SetupRun } from './setup.ts';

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

const now = Date.parse('2026-12-30T12:00:00Z');
const at = (before: number) => new Date(now - before).toISOString();
const run = (over: Partial<SetupRun>): SetupRun => ({
	id: 'r',
	schedule_id: 's',
	pipeline_name: 'shop',
	status: 'running',
	...over
});

test('a first read is told by how far it is', () => {
	const phase = (over: Partial<SetupRun>) => firstRead([run(over)], now)?.phase;
	assert.equal(phase({ status: 'pending' }), 'connecting');
	assert.equal(phase({ extracting_at: at(2) }), 'reading');
	assert.equal(phase({ extracting_at: at(2), writing_at: at(1) }), 'writing');
	assert.equal(phase({ status: 'failed', finished_at: at(1) }), undefined);
});

test('what a first read found is told for a while, in its own numbers', () => {
	const ended = { status: 'succeeded', assets_created: 40, assets_updated: 2, lineage_created: 12 };
	assert.deepEqual(firstRead([run({ ...ended, finished_at: at(1000) })], now), {
		phase: 'read',
		name: 'shop',
		things: 42,
		links: 12,
		others: 0
	});
	assert.equal(firstRead([run({ ...ended, finished_at: at(TOLD_FOR) })], now), null);
});

test('a later read of the same source is nothing new', () => {
	const before = run({ id: 'a', status: 'succeeded', finished_at: at(TOLD_FOR * 9) });
	assert.equal(firstRead([run({}), before], now), null);
	assert.equal(firstRead([run({}), { ...before, status: 'failed' }], now)?.phase, 'connecting');
	const second = run({ schedule_id: 't', pipeline_name: 'till' });
	assert.equal(firstRead([run({}), second, before], now)?.name, 'till');
	assert.equal(firstRead([run({}), second], now)?.others, 1);
});

test('the next step is the first that is neither done nor skipped', () => {
	const done = { source: true, model: false, agent: false };
	assert.equal(nextStep(['source', 'model', 'agent'], done, []), 'model');
	assert.equal(nextStep(['source', 'model', 'agent'], done, ['model']), 'agent');
	assert.equal(nextStep(['source', 'model', 'agent'], done, ['model', 'agent']), null);
});
