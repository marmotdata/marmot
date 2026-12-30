import assert from 'node:assert/strict';
import { test } from 'node:test';
import { beforeUndo, changeKicker, changeTitle } from './changeCard.ts';
import type { ActionStatus } from './api.ts';

const change = (status: ActionStatus, destructive = false, undone_at?: string) => ({
	status,
	destructive,
	undone_at,
	summary: 'Add a tag to an asset',
	display: { title: 'Tag orders as pii', done_title: 'Tagged orders as pii', verb: 'Add tag' }
});

test('the line above a change says what became of it', () => {
	const cases: [ActionStatus, string, string][] = [
		['pending', 'Wants to make a change', 'Wants to remove something'],
		['running', 'Making a change', 'Removing something'],
		['done', 'Made a change', 'Removed something'],
		['failed', 'Tried to make a change', 'Tried to remove something'],
		['rejected', 'Wanted to make a change', 'Wanted to remove something'],
		['expired', 'Wanted to make a change', 'Wanted to remove something'],
		['dismissed', 'Wanted to make a change', 'Wanted to remove something'],
		['waiting', 'Wants to make a change', 'Wants to remove something'],
		['stale', 'Wanted to make a change', 'Wanted to remove something']
	];
	for (const [status, made, removed] of cases) {
		assert.equal(changeKicker(change(status)), made, status);
		assert.equal(changeKicker(change(status, true)), removed, status);
	}
});

test('an undone change says that it was put back', () => {
	const at = '2026-01-01T00:00:00Z';
	assert.equal(changeKicker(change('done', false, at)), 'Made a change that you undid');
	assert.equal(changeKicker(change('done', true, at)), 'Removed something that you put back');
});

test('the title is in the past tense only once the change ran', () => {
	assert.equal(changeTitle(change('done')), 'Tagged orders as pii');
	assert.equal(changeTitle(change('done', false, '2026-01-01T00:00:00Z')), 'Tagged orders as pii');
	for (const status of [
		'pending',
		'running',
		'failed',
		'rejected',
		'expired',
		'dismissed',
		'waiting',
		'stale'
	] as const)
		assert.equal(changeTitle(change(status)), 'Tag orders as pii', status);
	assert.equal(
		changeTitle({ status: 'done', summary: 'Add a tag to an asset' }),
		'Add a tag to an asset'
	);
});

test('a reply written before its change was undone is known', () => {
	const at = (m: number) => new Date(Date.UTC(2026, 0, 1, 9, m)).toISOString();
	const said = (id: number, minute: number, text = 'Orders is tagged.') => ({
		id,
		role: 'assistant' as const,
		body: { text },
		created_at: at(minute)
	});
	const asked = (id: number, minute: number) => ({
		id,
		role: 'user' as const,
		body: { text: 'Tag orders' },
		created_at: at(minute)
	});
	const card = (id: number, action_id: string) => ({
		id,
		role: 'action' as const,
		body: { action_id },
		created_at: at(1)
	});
	const messages = [
		asked(1, 0),
		said(2, 1, 'Found it.'),
		card(3, 'a'),
		said(4, 2),
		asked(5, 3),
		said(6, 4)
	];
	assert.deepEqual(beforeUndo(messages, { a: { undone_at: at(9) } }), [4]);
	assert.deepEqual(beforeUndo(messages, { a: {} }), []);
	assert.deepEqual(beforeUndo(messages, {}), []);
	// One written after the change was put back knows of it
	assert.deepEqual(
		beforeUndo([...messages.slice(0, 3), said(7, 10)], { a: { undone_at: at(9) } }),
		[]
	);
});

test('a title turned round by an unseen character says so', () => {
	const title = 'Add the decision Refunds \u202Edevorppa';
	assert.equal(
		changeTitle({ status: 'pending', summary: '', display: { title, verb: 'Add entry' } }),
		'Add the decision Refunds [U+202E]devorppa'
	);
});
