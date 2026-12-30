import assert from 'node:assert/strict';
import { test } from 'node:test';
import { greetingName } from './greeting.ts';

test('the account every Marmot starts with is greeted without a name', () => {
	assert.equal(greetingName({ name: 'Admin User', username: 'admin' }), null);
	assert.equal(greetingName({ name: '', username: 'administrator' }), null);
});

test('whoever has a name is greeted by the first of it', () => {
	assert.equal(greetingName({ name: 'Ada Kestrel', username: 'admin' }), 'Ada');
	assert.equal(greetingName({ name: 'Admiral Finch' }), 'Admiral');
	assert.equal(greetingName({ name: 'ada@example.test', display_name: 'ada' }), 'Ada');
	assert.equal(greetingName(null), null);
});
