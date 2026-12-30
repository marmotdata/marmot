import assert from 'node:assert/strict';
import { test } from 'node:test';
import { shownTags } from './tags.ts';

test('a tag stored twice is shown once and an empty one not at all', () => {
	assert.deepEqual(shownTags(['finance', '', 'daily', 'finance', '']), ['finance', 'daily']);
	assert.deepEqual(shownTags(undefined), []);
	assert.deepEqual(shownTags(null), []);
});
