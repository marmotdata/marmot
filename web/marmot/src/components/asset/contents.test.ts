import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { LineageResponse } from '../../lib/lineage/types.ts';
import { whatStays } from './contents.ts';

const lineage = (held: string[], type = 'CONTAINS', partitions?: number) =>
	({
		nodes: [
			{ id: 'shop', type: 'Database', asset: { type: 'Database' }, depth: 0, partitions },
			...held.map((t, i) => ({ id: `${i}`, type: t, asset: { type: t }, depth: 1 }))
		],
		edges: held.map((_, i) => ({ id: `e${i}`, source: 'shop', target: `${i}`, type }))
	}) as unknown as LineageResponse;

const cases: [string, LineageResponse | null, string][] = [
	['nothing is said before the links are read', null, ''],
	['nothing is said of an asset that holds nothing', lineage([]), ''],
	['what data flows to is not in it', lineage(['Table'], 'DIRECT'), ''],
	['one', lineage(['Table']), 'What is in it stays until a run no longer finds it in the source.'],
	[
		'several of one type',
		lineage(['Table', 'Table']),
		'The 2 tables in it stay until a run no longer finds them in the source.'
	],
	[
		'several types',
		lineage(['Table', 'View', 'View']),
		'The 3 assets in it stay until a run no longer finds them in the source.'
	],
	[
		'partitions',
		lineage([], 'CONTAINS', 12),
		'The 12 partitions in it stay until a run no longer finds them in the source.'
	]
];
for (const [name, given, want] of cases)
	test(name, () => assert.equal(whatStays(given, 'shop'), want));

test('what holds the asset is not in it', () =>
	assert.equal(whatStays(lineage(['Table']), '0'), ''));
