import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { DefaultPrices, LocationSuggestion, ModelConnection } from './api.ts';
import {
	addressOf,
	defaultPrices,
	inferProtocol,
	inputOf,
	nameFor,
	onLocalhost,
	onThisMachine,
	pricesOf,
	shownName,
	startingContext,
	withScheme
} from './form.ts';

test('the API is told from the address, and without one from the model or the key', () => {
	assert.equal(inferProtocol('https://api.anthropic.com', 'claude-x'), 'anthropic');
	assert.equal(inferProtocol('', 'claude-x'), 'anthropic');
	assert.equal(inferProtocol('', 'x', 'sk-ant-1'), 'anthropic');
	assert.equal(inferProtocol('', 'gpt-oss:20b'), 'openai');
	// The key of some gateway is not sent to Anthropic for the model's name
	assert.equal(inferProtocol('', 'claude-x', 'sk-1234'), 'openai');
	// A gateway that serves Claude speaks the common API
	assert.equal(inferProtocol('http://litellm:4000/v1', 'claude-x', 'sk-ant-1'), 'openai');
	assert.equal(inferProtocol('https://notanthropic.com/v1', 'x'), 'openai');
	assert.equal(inferProtocol('https://anthropic.com.example.org/v1', 'x'), 'openai');
});

test('a key names its service only when no other service gives out its form', () => {
	const body = 'a1B2_c3-'.repeat(8);
	const hex = '0123456789abcdef'.repeat(4);
	for (const [key, want] of [
		[` sk-proj-${body}T3BlbkFJ${body} `, 'https://api.openai.com/v1'],
		[`sk-svcacct-${body}T3BlbkFJ${body}`, 'https://api.openai.com/v1'],
		[`sk-or-v1-${hex}`, 'https://openrouter.ai/api/v1'],
		// Not whole, or without the mark that makes it certain
		[`sk-or-v1-${hex.slice(1)}`, ''],
		[`sk-or-v1-${hex}0`, ''],
		[`sk-proj-${body}`, ''],
		// It manages an organization and answers nothing
		[`sk-admin-${body}T3BlbkFJ${body}`, ''],
		// DeepSeek, LiteLLM and many others
		['sk-0123456789abcdef0123456789abcdef', ''],
		['sk-1234', ''],
		// Named only in examples of their services' documentation
		['gsk_0123456789', ''],
		['xai-0123456789', ''],
		// One form for every Google service
		['AIza0123456789', ''],
		// It needs no address
		['sk-ant-api03-x', ''],
		['', '']
	])
		assert.equal(addressOf(key), want, key);
});

test('a model nobody named is called by its own name, once', () => {
	assert.equal(nameFor(' qwen3 ', []), 'qwen3');
	assert.equal(shownName('Qwen3-Q4_K_M.gguf'), 'Qwen3-Q4_K_M');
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

test('an address gets the scheme it lacks, and only a near one goes unencrypted', () => {
	for (const [typed, want] of [
		['localhost:11434', 'http://localhost:11434'],
		[' 192.168.1.20:8000/v1 ', 'http://192.168.1.20:8000/v1'],
		['172.20.0.4', 'http://172.20.0.4'],
		['172.40.0.4', 'https://172.40.0.4'],
		['api.openai.com/v1', 'https://api.openai.com/v1'],
		['http://models.example.com', 'http://models.example.com'],
		['', '']
	])
		assert.equal(withScheme(typed), want);
});

test('a service that names a huge window does not set a huge one', () => {
	assert.equal(startingContext(1_000_000), 200_000);
	assert.equal(startingContext(65_536), 65_536);
	assert.equal(startingContext(undefined), 0);
});

test('this machine is told from every other address', () => {
	for (const typed of [
		'localhost:11434',
		' http://127.0.0.1:11434/v1',
		'http://host.docker.internal/v1',
		'[::1]:1234',
		'LOCALHOST'
	])
		assert.equal(onThisMachine(typed), true, typed);
	for (const typed of [
		'',
		'localhost.example.com',
		'https://api.example.com/localhost',
		'10.0.0.5:11434'
	])
		assert.equal(onThisMachine(typed), false, typed);
});

test('in a container localhost is not the machine underneath', () => {
	assert.equal(onLocalhost('localhost:11434'), true);
	assert.equal(onLocalhost('http://host.docker.internal:11434/v1'), false);
});

const suggested = (more: object): LocationSuggestion => ({
	location_suggested: 'local',
	location_reason: '',
	location_reason_code: 'this_machine',
	...more
});

test('an empty price is the list price, nothing for a local model and otherwise unknown', () => {
	const list: DefaultPrices = {
		input_price_per_mtok: 4,
		output_price_per_mtok: 20,
		source: 'list'
	};
	const own = suggested({ location_suggested: 'external', default_prices: list });
	assert.equal(defaultPrices('external', own), list);
	assert.equal(defaultPrices('local', suggested({}))?.input_price_per_mtok, 0);
	assert.equal(defaultPrices('', suggested({})), undefined);
	assert.equal(defaultPrices('private', suggested({})), undefined);
	assert.equal(defaultPrices('local', suggested({ location_suggested: 'external' })), undefined);
	assert.equal(defaultPrices('local', null), undefined);
});

test('an entered price is never mixed with the list', () => {
	const c = {
		default_prices: {
			input_price_per_mtok: 4,
			output_price_per_mtok: 20,
			cached_input_price_per_mtok: 0.2,
			source: 'list'
		}
	} as ModelConnection;
	assert.deepEqual(pricesOf(c), { input: 4, output: 20, cached: 0.2 });
	assert.deepEqual(pricesOf({ ...c, input_price_per_mtok: 0, output_price_per_mtok: 0 }), {
		input: 0,
		output: 0,
		cached: undefined
	});
});
