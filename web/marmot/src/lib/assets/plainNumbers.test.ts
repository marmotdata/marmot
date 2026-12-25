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
