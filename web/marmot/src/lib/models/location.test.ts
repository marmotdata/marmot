import assert from 'node:assert/strict';
import { test } from 'node:test';
import { modelAndLocation } from './location.ts';

test('a model is named with where it runs only once that is declared', () => {
	assert.equal(modelAndLocation({ model: 'qwen3', location: 'local' }), 'qwen3 · Local');
	assert.equal(modelAndLocation({ model: 'qwen3' }), 'qwen3');
});
