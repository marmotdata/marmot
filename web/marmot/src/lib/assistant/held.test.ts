import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Action, ActionStatus } from './api.ts';
import { changeId, draftState, isAgentDraft, isToolChange, movedOn, toolChange } from './held.ts';

const draft = (status: ActionStatus, details?: unknown) => ({ status, details });
const open = { kind: 'agent_draft', version: 'v1', draft: { name: 'Shop check' } };
const agent = { id: 'a1', name: 'Shop check', url: '/agents/a1', enabled: true };

test('a drafted agent can be saved only while it waits and says which version it is', () => {
	assert.equal(draftState(draft('pending', open)), 'open');
	assert.equal(draftState(draft('pending', { ...open, version: '' })), 'lapsed');
	assert.equal(draftState(draft('pending')), 'lapsed', 'no details once it is no longer kept');
	assert.equal(draftState(draft('expired', open)), 'lapsed');
});

test('a draft that became an agent shows the agent, also when its action still waits', () => {
	assert.equal(draftState(draft('pending', { kind: 'agent_draft', agent })), 'saved');
	assert.equal(draftState(draft('done', { kind: 'agent_draft', agent })), 'saved');
	assert.equal(draftState(draft('rejected', { kind: 'agent_draft', agent })), 'saved');
	assert.equal(draftState(draft('done')), 'deleted', 'its agent was deleted since');
});

test('a draft that was turned down has nothing left to press', () => {
	assert.equal(draftState(draft('rejected', open)), 'closed');
	assert.equal(draftState(draft('dismissed', open)), 'closed');
});

test('each kind of card is told by what the server sends', () => {
	assert.equal(isAgentDraft({ operation: 'draft_agent' }), true);
	assert.equal(isAgentDraft({ operation: 'putAssetsTags' }), false);
	assert.equal(isToolChange({ stays: true, ref: 'tools:c1' }), true);
	assert.equal(isToolChange({ ref: 'agents:agent_draft:d1' }), false, 'a draft does not stay');
	assert.equal(toolChange({ details: undefined }), undefined);
	assert.equal(toolChange({ details: { id: 'c1' } }), undefined, 'nothing says what may be done');
	assert.ok(toolChange({ details: { id: 'c1', can: {} } }));
	assert.equal(
		changeId({ ref: 'tools:c1' }),
		'c1',
		'the page of a change knows it without the set'
	);
	assert.equal(changeId({ ref: 'c1' }), 'c1');
	assert.equal(changeId({ ref: 'tools:c1', details: { id: 'c2', can: {} } }), 'c2');
});

test('a new message lets go of what waited in the conversation, not of what is kept elsewhere', () => {
	const cards = {
		draft: { id: 'draft', status: 'pending' },
		change: { id: 'change', status: 'pending', stays: true },
		made: { id: 'made', status: 'done' }
	} as unknown as Record<string, Action>;
	const after = movedOn(cards);
	assert.deepEqual(
		Object.values(after).map((a) => a.status),
		['dismissed', 'pending', 'done']
	);
});
