import assert from 'node:assert/strict';
import { test } from 'node:test';
import { notFound, typeInPlural, whatWasRemoved } from './missing.ts';
import type { MissingAssets } from './pipeline.ts';

const plurals: [string, string][] = [
	['View', 'views'],
	['Data Source', 'data sources'],
	['DAG', 'DAGs'],
	['Query', 'queries'],
	['Key', 'keys'],
	['Index', 'indexes'],
	['Person', 'people']
];
for (const [type, plural] of plurals)
	test(`several of type ${type}`, () => assert.equal(typeInPlural(type), plural));

const views = { count: 8, types: [], none_of: [{ type: 'View', count: 8 }] };
const kept: [MissingAssets, string][] = [
	[views, 'No views were found this time. Marmot kept the 8 it knew.'],
	[
		{ ...views, count: 11 },
		'No views were found this time. Marmot kept the 8 it knew and 3 more that were in them.'
	],
	[
		{ count: 40, types: [], inside: [{ name: 'shop' }], inside_count: 1 },
		'Nothing was found in shop this time. Marmot kept the 40 it knew.'
	],
	[
		{ ...views, count: 48, inside: [{ name: 'shop' }], inside_count: 1 },
		'No views were found this time, and nothing in shop. Marmot kept the 48 it knew.'
	],
	[
		{ count: 40, types: [], nothing: true },
		'Nothing was found this time. Marmot kept the 40 it knew.'
	],
	[
		{ count: 0, types: [], nothing: true, others: 3 },
		'Nothing was found this time. Marmot kept the links, documents and glossary terms it knew.'
	]
];
for (const [missing, said] of kept) test(said, () => assert.equal(notFound(missing), said));

const by = { count: 5, types: [], removed_by: 'Ana' };
const settled: [MissingAssets, string][] = [
	[{ ...by, removed: 5 }, "Ana removed 5 assets that this run didn't find."],
	[
		{ ...by, removed: 0, still_described: 5 },
		'Another pipeline or a person still describes 5 of them, so they stay.'
	],
	[
		{ ...by, removed: 1, still_described: 4 },
		"Ana removed 1 asset that this run didn't find. Another pipeline or a person still describes 4 of them, so they stay."
	],
	[{ ...by, count: 0 }, "Ana removed what this run didn't find."]
];
for (const [missing, said] of settled)
	test(said, () => assert.equal(whatWasRemoved(missing), said));
