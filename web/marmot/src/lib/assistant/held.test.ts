import assert from 'node:assert/strict';
import { test } from 'node:test';
import { changeId, isToolChange, toolChange } from './held.ts';

test('a change through a tool is told by what the server sends', () => {
	assert.equal(isToolChange({ stays: true, ref: 'tools:c1' }), true);
	assert.equal(isToolChange({ ref: 'tools:c1' }), false, 'what does not stay is decided as before');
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
