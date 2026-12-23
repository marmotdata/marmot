import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Change } from './api.ts';
import {
	askedBy,
	askerName,
	changeTitle,
	exactJson,
	fieldChanges,
	phaseOf,
	pillOf,
	riskLine,
	shownValues,
	titleSays,
	worst,
	whoAsks,
	until,
	visible,
	warningsHeading,
	type Phase
} from './view.ts';

const NOW = Date.parse('2026-12-22T12:00:00Z');
const no = (code: string) => ({ allowed: false, code, reason: 'Because' });

function change(
	over: Partial<Change> = {},
	approve = { allowed: true } as Change['can']['approve']
) {
	return {
		id: 'a',
		action: 'set_count',
		source: 'counters',
		summary: 'Set counter to 3',
		status: 'pending',
		approvals: [],
		approvals_required: 1,
		outcome_unknown: false,
		expires_at: '2026-12-23T12:00:00Z',
		run_as: { type: 'user', id: 'u1', name: 'Bob Okafor' },
		can: { approve, reject: no('x'), replan: no('x'), undo: no('x') },
		...over
	} as unknown as Change;
}

test('an open change is for whoever may approve it, for others or on hold', () => {
	const cases: [string | null, Phase][] = [
		[null, 'yours'],
		['not_allowed', 'others'],
		['already_approved', 'others'],
		['not_signed_in', 'others'],
		['denied', 'held'],
		['paused', 'held'],
		['tool_off', 'held'],
		['runner_offline', 'held'],
		['starting', 'held'],
		['pipeline_deleted', 'held'],
		['plan_again', 'held'],
		['a_code_from_a_later_release', 'held']
	];
	for (const [code, phase] of cases) {
		assert.equal(phaseOf(change({}, code ? no(code) : { allowed: true }), NOW), phase, `${code}`);
	}
});

test('a change nobody approved in time is expired before the server gets round to closing it', () => {
	assert.equal(phaseOf(change({ expires_at: '2026-12-22T11:59:59Z' }), NOW), 'expired');
});

test('what became of a change follows its status', () => {
	const cases: [Partial<Change>, Phase][] = [
		[{ status: 'executing' }, 'running'],
		[{ status: 'succeeded' }, 'done'],
		[{ status: 'undone' }, 'undone'],
		[{ status: 'failed' }, 'failed'],
		[{ status: 'failed', outcome_unknown: true }, 'unknown'],
		[{ status: 'refused' }, 'refused'],
		[{ status: 'stale' }, 'stale'],
		[{ status: 'expired' }, 'expired'],
		[{ status: 'rejected', decided_by: 'user:ada' }, 'declined']
	];
	for (const [over, phase] of cases) assert.equal(phaseOf(change(over), NOW), phase);
});

test('a change its asker took back is cancelled, and one an approver turned down is declined', () => {
	assert.equal(phaseOf(change({ status: 'rejected', cancelled: true }), NOW), 'cancelled');
	assert.equal(phaseOf(change({ status: 'rejected', cancelled: false }), NOW), 'declined');
});

test('a tool is named as its plugin titled it, or by its name on an older change', () => {
	const long = { summary: 'x'.repeat(200) };
	assert.equal(changeTitle(change({ ...long, tool_title: 'Set count' })), 'Set count in counters');
	assert.equal(changeTitle(change(long)), 'set_count in counters');
});

test('a change with some of its approvals says so', () => {
	const some = change({
		approvals: [{ user_id: 'u', username: 'ada', name: 'Ada', approved_at: '' }]
	});
	assert.equal(pillOf('others', some).label, 'Partly approved');
	assert.equal(pillOf('others', change()).label, 'Waiting on others');
	assert.equal(pillOf('held', change({}, no('paused'))).label, 'Stopped');
	assert.equal(pillOf('held', change({}, no('tool_off'))).label, 'On hold');
});

test('only the fields that differ are listed', () => {
	assert.deepEqual(fieldChanges({ a: 1, b: 2, c: 'x' }, { a: 1, b: 3, d: { e: true } }), [
		{ field: 'b', before: '2', after: '3' },
		{ field: 'c', before: 'x', after: undefined },
		{ field: 'd', before: undefined, after: '{"e":true}' }
	]);
	assert.deepEqual(fieldChanges({ a: 1 }, undefined), [
		{ field: 'a', before: '1', after: undefined }
	]);
	assert.deepEqual(fieldChanges(undefined, null), []);
	assert.equal(fieldChanges([1], [2]), null, 'lists have no fields, so they are shown whole');
	assert.equal(fieldChanges('a', { b: 1 }), null);
});

test('characters nobody would see are written out, and ordinary text is left alone', () => {
	assert.equal(visible('pay\u200Broll'), 'pay[U+200B]roll');
	assert.equal(visible('a\u202Eb'), 'a[U+202E]b');
	assert.equal(visible('\u{E0041}'), '[U+E0041]');
	assert.equal(visible('a\u200D\u200C\uFE01b'), 'a\u200D[U+200C][U+FE01]b');
	assert.equal(visible('\u2764\uFE0F\u200D\u{1F525}'), '\u2764\uFE0F\u200D\u{1F525}');
	for (const plain of ['naïve café', 'می‌خواهم', '👩‍💻 ❤️', 'orders\nnext']) {
		assert.equal(visible(plain), plain);
	}
});

test('exact values stay the same value when unseen characters are escaped', () => {
	const params = { name: 'pay\u200Broll', flag: '\u{E0041}', note: 'a "b" \\u200b' };
	const shown = exactJson(params);
	assert.deepEqual(JSON.parse(shown), params);
	assert.ok(shown.includes('pay\\u200broll'));
});

test('a long summary gives way to the tool as a title', () => {
	assert.equal(changeTitle(change()), 'Set counter to 3');
	assert.equal(changeTitle(change({ undo_of: 'x' })), 'Set counter to 3 (undo)');
	assert.equal(changeTitle(change({ summary: 'x'.repeat(161) })), 'set_count in counters');
});

test('risk and time are in words', () => {
	assert.equal(riskLine({ risk: 0, reversibility: 'read_only' }), 'Only looks');
	assert.match(
		riskLine({ name: 'break_glass_scale', risk: 3, reversibility: 'reversible' }),
		/^Goes round what manages it/
	);
	assert.equal(
		riskLine({ risk: 3, reversibility: 'irreversible' }),
		'Can destroy data · Cannot be undone'
	);
	assert.equal(until('2026-12-22T12:14:00Z', NOW), 'in 14 minutes');
	assert.equal(until('2026-12-23T12:00:00Z', NOW), 'in 24 hours');
	assert.equal(until('2026-12-22T11:00:00Z', NOW), 'in 1 minute');
});

test("an undo is its asker's, whoever the change it undoes was made as", () => {
	const asked = change();
	assert.equal(askerName(asked), 'Bob Okafor');
	assert.equal(askedBy(asked, 'u1'), true);
	assert.equal(askedBy(asked, null), false);
	const undo = change({ undo_of: 'b', undo_asked_by: 'Ada Lovelace', undo_asked_by_id: 'u2' });
	assert.equal(askerName(undo), 'Ada Lovelace');
	assert.equal(askedBy(undo, 'u2'), true);
	assert.equal(askedBy(undo, 'u1'), false);
	// Someone since deleted: never the name on the change it undoes
	assert.equal(askerName(change({ undo_of: 'b', undo_asked_by_id: 'u2' })), 'Someone');
});

test('only someone who can approve a change now is told to check its warnings first', () => {
	assert.equal(warningsHeading('yours'), 'Check before you approve');
	for (const phase of ['others', 'held', 'running', 'done', 'undone', 'expired'] as Phase[])
		assert.equal(warningsHeading(phase), 'Warnings', phase);
});

test('a change that was undone says so and shows its values going back', () => {
	const of = { target: 'counter', target_kind: 'Counter', summary: 'Set counter to 3' };
	const plan = { ...of, before: { count: 1 }, after: { count: 3 }, diff: '+3' };
	const result = { ...of, before: { count: 2 }, after: { count: 3 } };
	const values = (over: Partial<Change>, phase: Phase) => {
		const shown = shownValues(change(over), phase);
		return [shown?.before, shown?.after];
	};
	assert.deepEqual(values({ plan }, 'yours'), [{ count: 1 }, { count: 3 }]);
	assert.deepEqual(values({ plan, result }, 'done'), [{ count: 2 }, { count: 3 }]);
	assert.deepEqual(values({ plan, result }, 'undone'), [{ count: 3 }, { count: 2 }]);
	assert.deepEqual(values({ plan }, 'undone'), [{ count: 3 }, { count: 1 }]);
	const onlyDiff = { ...of, diff: '+3' };
	assert.equal(shownValues(change({ plan: onlyDiff }), 'undone'), onlyDiff);
});

test('a card leaves out what its title says, and nothing the title only comes close to', () => {
	const c = { target: 'deployment/shop/checkout', target_kind: 'kubernetes/deployment' };
	const plan = {
		...change({}).plan,
		before: { replicas: 3 },
		after: { replicas: 5 }
	} as Change['plan'];
	const says = (title: string, p = plan, of = c) => titleSays(of, title, p);
	assert.deepEqual(says('Scale shop/checkout from 3 to 5'), { values: true, target: true });
	const to = (before: unknown, after: unknown) => ({ ...plan!, before, after }) as Change['plan'];
	const values = (title: string, p = plan) => says(title, p).values;
	assert.equal(values('Scale shop/checkout from 5 to 3'), false, 'the other way round');
	assert.equal(
		values('Scale shop/checkout from 3 to 5', to({ min: 3, max: 5 }, { min: 5, max: 3 })),
		false,
		'two fields change'
	);
	assert.equal(values('Scale api 5 up from 3'), false);
	assert.equal(values('Scale it from 1,000 to 5', to({ n: 0 }, { n: 5 })), false);
	assert.equal(values('Scale it from 3 to 5 thousand'), false);
	const api = { target: 'deployment/api', target_kind: 'kubernetes/deployment' };
	assert.equal(says('Restart api gateway', plan, api).target, false, 'a word is not its name');
	assert.deepEqual(says('Scale shop/checkout-eu from 3 to 50'), { values: false, target: false });
	assert.deepEqual(says('Scale eu/shop/checkout to 5.5'), { values: false, target: false });
	assert.equal(says('Scale shop/checkout.').target, true, 'the end of a sentence');
	assert.equal(says('Scale shop/checkout.eu').target, false);
	assert.equal(says('Scale shop/checkout from 3 to 5', { ...plan!, diff: '-a' }).values, false);
	assert.equal(
		says('Label shop/checkout from 3 to 5', plan, { ...c, target_kind: 'kubernetes/pod' }).target,
		false,
		'its first part is no kind, so it has to be named'
	);
});

test('the line above a change says who asks', () => {
	const by = (of: Partial<Change>, me = 'u2', waits = true) =>
		whoAsks(change({ run_as: { type: 'user', id: 'u1', name: 'Alice' }, ...of }), waits, me);
	assert.equal(by({}), 'Alice asks');
	assert.equal(by({}, 'u1'), 'You asked for this');
	assert.equal(
		by({ task_name: 'Night watch' }),
		"Alice's agent Night watch wants to make a change"
	);
	assert.equal(
		by({ task_name: 'Night watch' }, 'u1', false),
		'Asked for by your agent Night watch'
	);
	assert.equal(by({ task_name: 'Night watch', undo_of: 'c0', undo_asked_by: 'Bob' }), 'Bob asks');
});

test('a change that goes round what manages its target is not said to destroy data when it can be put back', () => {
	const c = { risk: 3, path: 'break_glass', reversibility: 'reversible' };
	assert.equal(worst(c), 'Goes round what manages it');
	assert.equal(worst({ ...c, reversibility: 'irreversible' }), 'Can destroy data');
	assert.equal(worst({ ...c, path: 'direct' }), 'Can destroy data');
});
