import assert from 'node:assert/strict';
import { test } from 'node:test';
import { plainNumbers } from './plainNumbers.ts';

test('numbers that name something are text', () => {
	for (const field of [
		'port',
		'tcp_port',
		'id',
		'project_id',
		'iid',
		'owner_uid',
		'vmid',
		'format_version',
		'year',
		'number',
		'PROJECT_ID',
		'projectId',
		'fiscalYear'
	])
		assert.deepEqual({ ...plainNumbers({ [field]: 25532 }) }, { [field]: '25532' }, field);
});

test('a revision and the VMs a clone came from are text', () => {
	const shown = plainNumbers({ revision: 1204, cloned_from: [9000, 10001] });
	assert.equal(String(shown.revision), '1204');
	assert.deepEqual([...shown.cloned_from], ['9000', '10001']);
});

test('numbers that count or measure stay numbers', () => {
	for (const field of [
		'row_count',
		'size_bytes',
		'ports',
		'versions',
		'version_count',
		'input_port_count',
		'support',
		'paid',
		'conversion',
		'number_of_nodes',
		'retention_ms'
	])
		assert.deepEqual({ ...plainNumbers({ [field]: 25532 }) }, { [field]: 25532 }, field);
});

test('lists and nested values follow their own field', () => {
	const shown = plainNumbers({
		container_ports: [8080, 25532],
		buckets: [1000, 2000],
		server: { port: 25532, rows: 25532 },
		hosts: [{ port: 25532 }],
		none: null
	});
	assert.deepEqual([...shown.container_ports], ['8080', '25532']);
	assert.deepEqual([...shown.buckets], [1000, 2000]);
	assert.deepEqual({ ...shown.server }, { port: '25532', rows: 25532 });
	assert.deepEqual({ ...shown.hosts[0] }, { port: '25532' });
	assert.equal(shown.none, null);
});

test('the raw JSON is what the plugin sent', () => {
	const sent = { port: 25532, container_ports: [8080], server: { version: 3 }, name: 'x' };
	assert.equal(JSON.stringify(plainNumbers(sent)), JSON.stringify(sent));
	assert.equal(JSON.stringify(plainNumbers(sent).container_ports), '[8080]');
	assert.deepEqual(Object.keys(plainNumbers(sent)), Object.keys(sent));
	assert.equal(sent.port, 25532);
});

test('moments are dates, in milliseconds and in seconds', () => {
	const shown = plainNumbers({
		created_time: 1767225600000,
		last_updated_ms: 1767225600123,
		created_at: 1767225600,
		createdAt: 1767225600,
		timestamp: 1767225600,
		snapshots: [{ updated: 1767225600000 }]
	});
	assert.equal(shown.created_time, '2026-01-01T00:00:00.000Z');
	assert.equal(shown.last_updated_ms, '2026-01-01T00:00:00.123Z');
	for (const at of [shown.created_at, shown.createdAt, shown.timestamp, shown.snapshots[0].updated])
		assert.equal(at, '2026-01-01T00:00:00.000Z');
	assert.equal(JSON.parse(JSON.stringify(shown)).created_time, 1767225600000);
});

test('lengths of time stay numbers', () => {
	const lengths = {
		retention_ms: 2592000000,
		delete_retention_ms: 86400000,
		barrier_interval_ms: 1000,
		duration_ms: 1234567,
		retention_time: 90,
		last_run_execution_time: 12.5,
		receive_message_wait_time: 20,
		retention_forever_ms: -1,
		segment_ms: Number.MAX_SAFE_INTEGER,
		updated: 12500,
		format: 1767225600000,
		client_timeout: 1767225600
	};
	assert.deepEqual({ ...plainNumbers(lengths) }, lengths);
});
