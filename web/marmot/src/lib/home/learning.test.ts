import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
	doingNow,
	doubtWords,
	known,
	lessonWords,
	pace,
	phaseNow,
	worthTelling,
	wouldHelpWords,
	type Learned,
	type Lesson,
	type Now
} from './learning.ts';

const nothing: Learned = {
	working: false,
	now: [],
	things: 0,
	links: 0,
	joins: { proved: 0 },
	newest: [],
	to_confirm: []
};
const at = '2026-12-30T12:00:00Z';
const join: Lesson = {
	what: 'join',
	of: 'parts',
	mrn: 'mrn://asset/table/kelp/parts',
	with: 'colours',
	with_mrn: 'mrn://asset/table/kelp/colours',
	columns: ['color_id'],
	values: 131,
	values_found: 131,
	standing: 'fact',
	at
};
const busyWith = (now: Now): Learned => ({ ...nothing, working: true, now: [now] });
const said = (l: Lesson) =>
	lessonWords(l)
		.map((p) => p.text)
		.join('');

test('a Marmot that knows nothing and does nothing has nothing to tell', () => {
	assert.equal(worthTelling(nothing), false);
	assert.equal(worthTelling({ ...nothing, working: true }), true);
	assert.equal(worthTelling({ ...nothing, last_learned_at: at }), true);
	assert.equal(worthTelling({ ...nothing, links: 1 }), true);
});

test('only what runs is told, by its name where there is one', () => {
	assert.equal(doingNow({ ...busyWith({ doing: 'reading', of: 'shop' }), working: false }), '');
	assert.equal(doingNow(busyWith({ doing: 'reading', of: 'shop' })), 'Reading shop');
	assert.equal(
		doingNow(busyWith({ doing: 'joining', of: 'parts', with: 'colours' })),
		'Comparing parts with colours'
	);
	assert.equal(
		doingNow(busyWith({ doing: 'joining', of: 'parts', with: 'parts' })),
		'Checking which tables join'
	);
	assert.equal(doingNow(busyWith({ doing: 'linking' })), 'Finding what is linked');
	assert.equal(
		doingNow(busyWith({ doing: 'dreaming' as Now['doing'] })),
		'Learning from what it read'
	);
	assert.equal(doingNow({ ...nothing, working: true }), 'Learning from what it read');
});

test('what is read out names no single thing, so that it changes with the phase alone', () => {
	const one = phaseNow(busyWith({ doing: 'counting', of: 'parts' }));
	assert.equal(one, phaseNow(busyWith({ doing: 'counting', of: 'colours' })));
	assert.notEqual(one, phaseNow(busyWith({ doing: 'joining', of: 'parts', with: 'colours' })));
	assert.equal(phaseNow(nothing), '');
});

test('a number that is none is left out', () => {
	assert.deepEqual(known(nothing), []);
	assert.deepEqual(known({ ...nothing, links: 1204, joins: { proved: 1 } }), [
		'1,204 links',
		'1 join proved'
	]);
	assert.deepEqual(known({ ...nothing, to_confirm: [{ ...join, line: 'l' }] }), ['1 to confirm']);
});

test('what was learned is a sentence whose names lead somewhere', () => {
	assert.equal(said(join), 'parts joins to colours by color_id, all 131 values match');
	assert.deepEqual(
		lessonWords(join).filter((p) => p.mrn),
		[
			{ text: 'parts', mrn: join.mrn },
			{ text: 'colours', mrn: join.with_mrn }
		]
	);
	assert.equal(
		said({ ...join, values: 1500, values_found: 1499 }),
		'parts joins to colours by color_id, 1,499 of 1,500 values match'
	);
	// Of a column about one person no values are told
	assert.equal(
		said({ ...join, values: undefined, values_found: undefined }),
		'parts joins to colours by color_id'
	);
	assert.equal(said({ ...join, what: 'link' }), 'parts is linked to colours');
	assert.equal(said({ ...join, what: 'replaces' }), 'parts replaces colours');
	assert.equal(
		said({ ...join, what: 'span', said: 'sold_on runs from 2020-01-01 to 2026-12-29' }),
		'parts: sold_on runs from 2020-01-01 to 2026-12-29'
	);
	assert.equal(
		said({ ...join, what: 'repeats', columns: ['kind'] }),
		'parts may hold the same thing twice, by kind'
	);
});

test('a name that looks like a sentence of its own stays a name', () => {
	const odd = lessonWords({ ...join, of: '{other} $& $1' });
	assert.equal(odd[0].text, '{other} $& $1');
});

test('Home asks soon after a change and ever more seldom while the answer is the same', () => {
	const waits = (working: boolean) => {
		let wait = pace(0, working, false);
		return Array.from({ length: 7 }, () => {
			const before = wait;
			wait = pace(wait, working, false);
			return before / 1000;
		});
	};
	assert.deepEqual(waits(true), [3, 6, 10, 10, 10, 10, 10]);
	assert.deepEqual(waits(false), [5, 10, 20, 40, 80, 120, 120]);
	assert.equal(pace(120_000, false, true), 5000);
	assert.equal(pace(120_000, true, false), 10_000);
});

test('a join that may be chance is said to be likely, with what leaves it open', () => {
	const q = { ...join, standing: 'likely', doubt: 'counts_up' } as const;
	assert.equal(said(q), 'parts probably joins to colours by color_id');
	assert.equal(
		doubtWords({ ...q, values: 6000, values_found: 6000 }),
		'All 6,000 values match, but both columns only count up, so it could be chance'
	);
	assert.match(doubtWords({ ...q, values: 6000, values_found: 5990 }), /^5,990 of 6,000 values/);
	assert.match(doubtWords({ ...q, doubt: 'few', values: 3, values_found: 3 }), /^All 3 .* so few/);
	assert.match(doubtWords({ ...q, doubt: 'few', values: 1, values_found: 1 }), /^The only value /);
	const personal = { ...q, values: undefined, values_found: undefined };
	assert.doesNotMatch(doubtWords(personal) + doubtWords({ ...personal, doubt: 'few' }), /\d/);
});

test('a source that would help is told with where the things are from, and counted in the line', () => {
	const help = {
		id: 'x',
		plugin_id: 'googledrive',
		name: 'Google Drive',
		things: 1340,
		hosts: ['docs.google.com'],
		readable: 212
	};
	assert.equal(
		wouldHelpWords({ ...help, from: ['Jira'] }),
		'1,340 things from Jira link to docs.google.com'
	);
	assert.equal(
		wouldHelpWords({ ...help, from: ['Confluence', 'Jira'] }),
		'1,340 things from Confluence and Jira link to docs.google.com'
	);
	assert.equal(
		wouldHelpWords({ ...help, hosts: ['docs.google.com', 'drive.google.com'] }),
		'1,340 things link to docs.google.com and drive.google.com'
	);
	assert.deepEqual(known({ ...nothing, would_help: help }), ['1 would help']);
	assert.equal(worthTelling({ ...nothing, would_help: help }), true);
});
