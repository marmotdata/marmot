import { test } from 'node:test';
import assert from 'node:assert/strict';
import { renderResult, type Block, type Inline } from './template.ts';
import type { ResultTable, RunResult } from './api.ts';

const machines: ResultTable = {
	id: 'machines',
	query: 'q1',
	query_id: 'a',
	columns: ['machine', 'days'],
	rows: [
		['Dryer 4', 12],
		['Press 2', 31]
	],
	truncated: false
};

const result = (template: string, tables: ResultTable[] = [], summary = 'x') =>
	({
		outcome: 'completed',
		template,
		summary,
		tables,
		queries: [],
		figures: [
			{
				id: 'n',
				label: 'n',
				display: '9',
				value: 9,
				query: 'q1',
				query_id: 'a',
				row: 1,
				column: 'n'
			}
		]
	}) as unknown as RunResult;

const said = (parts: Inline[]) =>
	parts.map((p) => (p.kind === 'figure' ? p.figure.display : p.text)).join('');

const drawn = (blocks: Block[]) =>
	blocks.map((b) => {
		if (b.kind === 'grid') return [b.header, ...b.rows].map((row) => row.map(said));
		if (b.kind === 'table') return b.table.id;
		if (b.kind === 'list') return b.items.map(said).join('; ');
		return b.lines.map(said).join(' / ');
	});

test('a table the text never places is shown at its end', () => {
	for (const text of [
		'19 machines are in the table below.',
		'Old faults, listed.\n\n- one',
		'# Faults'
	]) {
		const blocks = renderResult(result(text, [machines])).blocks;
		assert.equal(drawn(blocks).at(-1), 'machines', text);
	}
	assert.deepEqual(
		drawn(renderResult(result('Here:\n\n{{table:machines}}\n\nThat is all.', [machines])).blocks),
		['Here:', 'machines', 'That is all.']
	);
	const none = { ...machines, rows: [] };
	const single = { ...machines, columns: ['n'], rows: [[4]] };
	for (const table of [none, single])
		assert.deepEqual(drawn(renderResult(result('Nothing old.', [table])).blocks), ['Nothing old.']);
});

test('a table typed as text is drawn as one', () => {
	const cases: [string, unknown[]][] = [
		[
			'Bills:\n\n| Kind | Oct | Nov |\n|---|---|---|\n| Dryer repairs | {{n}} | 13 |\n\nUp a lot.',
			[
				'Bills:',
				[
					['Kind', 'Oct', 'Nov'],
					['Dryer repairs', '9', '13']
				],
				'Up a lot.'
			]
		],
		[
			'Depot | Bags\n:--- | ---:\nMill Lane | 4\nQuay | 7',
			[
				[
					['Depot', 'Bags'],
					['Mill Lane', '4'],
					['Quay', '7']
				]
			]
		],
		[
			'By van:\n| Van | State |\n| --- | :-: |\n| 7 | **off the road** |\nCall the garage.',
			[
				'By van:',
				[
					['Van', 'State'],
					['7', 'off the road']
				],
				'Call the garage.'
			]
		],
		[
			'| Route | Kg |\n| North | 20 |\n| South | 30 |',
			[
				[
					['Route', 'Kg'],
					['North', '20'],
					['South', '30']
				]
			]
		],
		[
			'| Name | Note |\n|---|---|\n| a \\| b | `x|y` |\n| short |',
			[
				[
					['Name', 'Note'],
					['a | b', 'x|y'],
					['short', '']
				]
			]
		],
		['| Only |\n|---|\n| {{n}} |', [[['Only'], ['9']]]],
		['One of a | b | c is enough.', ['One of a | b | c is enough.']],
		['Yes | No\nThen a line.', ['Yes | No / Then a line.']],
		['| a lone line |', ['| a lone line |']],
		['A heading\n---\nand text', ['A heading / --- / and text']]
	];
	for (const [text, want] of cases)
		assert.deepEqual(drawn(renderResult(result(text)).blocks), want, text);
});

test('a typed table in the summary shown instead of the text is drawn too', () => {
	const shown = renderResult(
		result('{{gone}}', [], '**By depot**\n\n| Depot |\n| --- |\n| Quay |')
	);
	assert.equal(shown.fromSummary, true);
	assert.deepEqual(drawn(shown.blocks), ['By depot', [['Depot'], ['Quay']]]);
});
