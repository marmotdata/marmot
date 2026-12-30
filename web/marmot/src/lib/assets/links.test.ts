import assert from 'node:assert/strict';
import { test } from 'node:test';
import { neighbours, type AssetLink, type LinkedAsset } from './links.ts';

const asset = (name: string, type = 'Service'): LinkedAsset => ({
	id: name,
	mrn: name,
	name,
	type,
	providers: ['Kubernetes']
});
const link: AssetLink = {
	relation: 'served_by',
	outgoing: false,
	asset: asset('Loki', 'DataSource'),
	evidence: 'address',
	since: '',
	seen_at: ''
};
const edge = (source: string, target: string, type: string) => ({ source, target, type });
const hows = (n: { how: string; asset: LinkedAsset }[]) => n.map((x) => `${x.how} ${x.asset.name}`);

test('a service is told by what uses it, what it exposes and where it is', () => {
	const all = [asset('monitoring', 'Namespace'), asset('loki-0', 'StatefulSet'), asset('loki')];
	assert.deepEqual(
		hows(
			neighbours(
				'loki',
				[link],
				[
					edge('monitoring', 'loki', 'CONTAINS'),
					edge('loki', 'loki-0', 'EXPOSES'),
					edge('loki', 'loki-0', 'EXPOSES')
				],
				all
			)
		),
		['<served_by Loki', '>EXPOSES loki-0', '<CONTAINS monitoring']
	);
});

test('a table in its schema has nothing to tell, nor has what only moves data or could not be read', () => {
	const all = [asset('public', 'Schema'), asset('orders', 'Table'), asset('daily', 'View')];
	const edges = [
		edge('public', 'orders', 'CONTAINS'),
		edge('orders', 'daily', 'VIEW_OF'),
		edge('unknown', 'orders', 'DEPLOYS')
	];
	assert.deepEqual(neighbours('orders', [], edges, all), []);
});

test('a link that lineage has as well is told once', () => {
	const edges = [{ ...edge('loki', 'Loki', 'RUNS'), origin: 'linked' as const }];
	assert.deepEqual(hows(neighbours('loki', [link], edges, [asset('Loki')])), ['<served_by Loki']);
});
