import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
	failedTitle,
	kindsInWords,
	moreNeeds,
	needTitle,
	needWhy,
	type Need,
	type Needs
} from './needs.ts';

const need = (n: Partial<Need>): Need => ({
	kind: 'change',
	id: '1',
	title: 'x',
	why: 'you',
	...n
});

const titles: [Partial<Need>, string][] = [
	[{ title: 'Restart checkout' }, 'Restart checkout'],
	[{ title: 'Restart checkout', undo: true }, 'Restart checkout (undo)'],
	[{ kind: 'pipeline', title: 'orders' }, 'orders failed its last run'],
	[{ kind: 'review', title: 'Refunds' }, 'Refunds is due for review'],
	[{ kind: 'pipeline', title: 'or\u202eders' }, 'or[U+202E]ders failed its last run']
];
for (const [n, want] of titles) test(want, () => assert.equal(needTitle(need(n)), want));

test('every reason has words of its own', () => {
	const given: Partial<Need>[] = [
		{ why: 'you' },
		{ why: 'team' },
		{ why: 'may' },
		{ kind: 'pipeline', why: 'you' },
		{ kind: 'pipeline', why: 'team' },
		{ kind: 'pipeline', why: 'set_up' },
		{ kind: 'pipeline', why: 'nobody' }
	];
	assert.equal(new Set(given.map((n) => needWhy(need(n)))).size, given.length);
});

test('what is not a row is counted by kind', () => {
	const needs: Needs = {
		rows: [need({}), need({ id: '2' }), need({ kind: 'pipeline' })],
		looked: [
			{ kind: 'change', total: 5000 },
			{ kind: 'pipeline', total: 1 },
			{ kind: 'review', total: 1 }
		],
		unread: []
	};
	assert.deepEqual(moreNeeds(needs), [
		{ kind: 'change', label: '4,998 more changes' },
		{ kind: 'review', label: '1 more entry to review' }
	]);
});

test('what was looked at is named', () => {
	assert.equal(kindsInWords(['change', 'pipeline']), 'changes to approve and your pipelines');
});

test('jobs that failed are one line with a count, whatever their name holds', () => {
	const job = { id: '1', name: 'load_payouts', mrn: '', at: '', others: 0 };
	assert.equal(failedTitle(job), 'load_payouts failed its last run');
	assert.equal(
		failedTitle({ ...job, others: 1 }),
		'load_payouts and 1 more job failed their last run'
	);
	assert.equal(
		failedTitle({ ...job, name: 'lo\u202ead', others: 1200 }),
		'lo[U+202E]ad and 1,200 more jobs failed their last run'
	);
	assert.equal(kindsInWords(['job']), 'failed jobs');
});
