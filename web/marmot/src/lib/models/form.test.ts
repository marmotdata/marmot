import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ModelConnection } from './api.ts';
import { inferProtocol, inputOf, nameFor } from './form.ts';

test('the API is told from the address, and without one from the model or the key', () => {
	assert.equal(inferProtocol('https://api.anthropic.com', 'claude-x'), 'anthropic');
	assert.equal(inferProtocol('', 'claude-x'), 'anthropic');
	assert.equal(inferProtocol('', 'x', 'sk-ant-1'), 'anthropic');
	assert.equal(inferProtocol('', 'gpt-oss:20b'), 'openai');
	// A gateway that serves Claude speaks the common API
	assert.equal(inferProtocol('http://litellm:4000/v1', 'claude-x', 'sk-ant-1'), 'openai');
	assert.equal(inferProtocol('https://notanthropic.com/v1', 'x'), 'openai');
	assert.equal(inferProtocol('https://anthropic.com.example.org/v1', 'x'), 'openai');
});

test('a model nobody named is called by its own name, once', () => {
	assert.equal(nameFor(' qwen3 ', []), 'qwen3');
	assert.equal(nameFor('qwen3', ['Qwen3', 'qwen3 2']), 'qwen3 3');
});

test('changing one part of a connection sends the rest as it was', () => {
	const c = {
		id: 'a',
		name: 'Claude',
		protocol: 'anthropic',
		base_url: '',
		model: 'claude-x',
		context_tokens: 200_000,
		max_output_tokens: 0,
		effort: 'high',
		cached_input_price_per_mtok: 0,
		location: 'private',
		has_api_key: true
	} as ModelConnection;
	const sent = inputOf(c);
	assert.equal(sent.location, 'private');
	assert.equal(sent.cached_input_price_per_mtok, 0);
	assert.equal(sent.effort, 'high');
	assert.ok(!('api_key' in sent) && !('clear_api_key' in sent) && !('id' in sent));
});
