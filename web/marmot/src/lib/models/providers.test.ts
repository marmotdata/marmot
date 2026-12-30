import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { LocationSuggestion, ModelConnection } from './api.ts';
import {
	addressFor,
	chooseRunner,
	noService,
	originOf,
	privateDataOf,
	providers,
	ruleWithholds,
	runnerOf,
	runnerOfKey,
	runsAt,
	typeKey,
	type Runner,
	type Service
} from './providers.ts';

const body = 'a1B2_c3-'.repeat(8);
const openAIKey = `sk-proj-${body}T3BlbkFJ${body}`;
const openRouterKey = `sk-or-v1-${'0123456789abcdef'.repeat(4)}`;
const everyone: Runner[] = [...providers.map((p) => p.id), 'own', 'other'];

test('each provider settles its address and API', () => {
	const at = Object.fromEntries(
		providers.map((p) => {
			const { protocol, base_url } = addressFor(chooseRunner(noService, p.id))!;
			return [p.id, [protocol, base_url]];
		})
	);
	assert.deepEqual(at, {
		anthropic: ['anthropic', ''],
		deepseek: ['openai', 'https://api.deepseek.com'],
		gemini: ['openai', 'https://generativelanguage.googleapis.com/v1beta/openai'],
		groq: ['openai', 'https://api.groq.com/openai/v1'],
		mistral: ['openai', 'https://api.mistral.ai/v1'],
		openai: ['openai', 'https://api.openai.com/v1'],
		openrouter: ['openai', 'https://openrouter.ai/api/v1'],
		xai: ['openai', 'https://api.grok.com/v1']
	});
	const names = providers.map((p) => p.name);
	assert.deepEqual(names, [...names].sort(), 'none comes first for another reason than its name');
});

test('a key never follows a change of who runs the model', () => {
	for (const from of everyone)
		for (const to of everyone) {
			const typed = { ...chooseRunner(noService, from), apiKey: 'given-to-the-first', model: 'x' };
			const next = chooseRunner(typed, to);
			assert.equal(next.apiKey, from === to ? 'given-to-the-first' : '', `${from} to ${to}`);
			if (from !== to) assert.equal(next.model, '', 'the next service has other models');
		}
});

test('a key goes nowhere until its service is known', () => {
	const typed = typeKey(noService, 'sk-0123456789abcdef0123456789abcdef');
	assert.equal(typed.runner, '');
	assert.equal(addressFor(typed), undefined);
	// The choice says where the key is for, so it is not asked for twice
	const chosen = chooseRunner(typed, 'deepseek');
	assert.equal(chosen.apiKey, typed.apiKey);
	assert.equal(addressFor(chosen)?.base_url, 'https://api.deepseek.com');
	for (const runner of ['own', 'other'] as const) {
		const open = chooseRunner(typed, runner);
		assert.equal(addressFor(open), undefined, 'an address is still to come');
		// Whatever the key or the API chosen look like, it is not sent to Anthropic by itself
		assert.equal(addressFor({ ...open, apiKey: 'sk-ant-1', format: 'anthropic' }), undefined);
	}
	const without: Service = { ...chooseRunner(noService, 'anthropic'), format: 'openai' };
	assert.equal(addressFor(without), undefined, 'the other API has no address of its own');
});

test('a key that is certain chooses its provider, and leaves with it', () => {
	assert.equal(runnerOfKey(openAIKey), 'openai');
	assert.equal(runnerOfKey(openRouterKey), 'openrouter');
	assert.equal(runnerOfKey(' sk-ant-api03-x '), 'anthropic');
	assert.equal(runnerOfKey('gsk_0123456789'), '');

	const pasted = typeKey(noService, openAIKey);
	assert.deepEqual(
		[pasted.runner, pasted.apiKey, addressFor(pasted)?.base_url],
		['openai', openAIKey, 'https://api.openai.com/v1']
	);
	assert.equal(typeKey(pasted, openRouterKey).runner, 'openrouter');
	const gone = typeKey(pasted, 'sk-1234');
	assert.deepEqual([gone.runner, gone.baseURL, gone.apiKey], ['', '', 'sk-1234']);
	assert.equal(chooseRunner(pasted, 'groq').apiKey, '');
});

test('a key does not overrule who a person chose', () => {
	const chosen = { ...chooseRunner(noService, 'other'), baseURL: 'https://gateway.example.com/v1' };
	const typed = typeKey(chosen, openAIKey);
	assert.deepEqual([typed.runner, typed.baseURL], ['other', chosen.baseURL]);
	// Pressing the one the key chose makes it theirs
	const confirmed = chooseRunner(typeKey(noService, openAIKey), 'openai');
	assert.equal(confirmed.apiKey, openAIKey);
	assert.equal(typeKey(confirmed, openRouterKey).runner, 'openai');
});

test('a key belongs to one server, whatever the path', () => {
	const at = (baseURL: string, more: Partial<Service> = {}) =>
		originOf({ ...noService, baseURL, ...more });
	assert.equal(at('https://gateway.example.com/v1'), at('gateway.example.com/v2'));
	for (const other of ['https://example.com/v1', 'https://gateway.example.com:8443/v1', ''])
		assert.notEqual(at(other), at('https://gateway.example.com/v1'), other);
	const anthropic = chooseRunner(noService, 'anthropic');
	assert.equal(
		originOf(anthropic),
		originOf({ ...anthropic, baseURL: 'https://api.anthropic.com' })
	);
});

test('a connected model shows who runs it', () => {
	const at = (base_url: string, more: Partial<ModelConnection> = {}) =>
		runnerOf({ protocol: 'openai', base_url, ...more });
	assert.equal(at('', { protocol: 'anthropic' }), 'anthropic');
	assert.equal(at('https://api.anthropic.com', { protocol: 'anthropic' }), 'anthropic');
	assert.equal(at('https://api.openai.com/v1'), 'openai');
	assert.equal(at('https://api.openai.com.example.org/v1'), 'other');
	// DeepSeek also speaks the other API, at the same host
	assert.equal(at('https://api.deepseek.com/anthropic', { protocol: 'anthropic' }), 'other');
	assert.equal(at('http://nas:11434/v1', { location: 'local' }), 'own');
	assert.equal(at('http://nas:11434/v1', { location_suggested: 'local' }), 'own');
	assert.equal(
		at('http://nas:4000/v1', { location: 'external', location_suggested: 'local' }),
		'other'
	);
	assert.equal(at('not an address'), 'other');
});

const seems = (location_suggested: 'local' | 'external'): LocationSuggestion => ({
	location_suggested,
	location_reason: '',
	location_reason_code: 'this_machine'
});

test('a model is local only when somebody runs it and nothing says otherwise', () => {
	for (const runner of everyone.filter((r) => r !== 'own'))
		assert.equal(runsAt(runner, seems('local')), 'external', runner);
	assert.equal(runsAt('own', seems('local')), 'local');
	assert.equal(runsAt('own', seems('external')), 'external', 'a public address or a hosted name');
	assert.equal(runsAt('own', undefined), '', 'still being looked at');
	assert.equal(runsAt('own', null), 'external', 'nobody could tell');
	assert.equal(runsAt('', seems('local')), '');
});

test('a stricter rule for everyone keeps private data from a model it may be allowed for', () => {
	const kept = (allowed?: 'per_model' | 'local_private' | 'local' | 'any') =>
		(['local', 'private', 'external', ''] as const).map((l) => ruleWithholds(allowed, l));
	assert.deepEqual(kept('per_model'), [false, false, false, false]);
	assert.deepEqual(kept('any'), [false, false, false, false]);
	assert.deepEqual(kept('local_private'), [false, false, true, true]);
	assert.deepEqual(kept('local'), [false, true, true, true]);
	assert.deepEqual(kept(), [false, false, false, false], 'the server holds to it all the same');
});

test('what the box says is saved for a new model, and for another only when it changes something', () => {
	const box = {
		withhold: false,
		touched: false,
		editing: null,
		moved: false,
		allowed: 'per_model' as const,
		location: 'external' as const
	};
	assert.equal(privateDataOf(box), 'allowed');
	assert.equal(privateDataOf({ ...box, withhold: true }), 'withheld');

	const editing = { location: 'external' } as ModelConnection;
	assert.equal(
		privateDataOf({ ...box, editing, withhold: true }),
		undefined,
		'nobody chose, nor now'
	);
	assert.equal(privateDataOf({ ...box, editing, withhold: true, touched: true }), 'withheld');
	assert.equal(privateDataOf({ ...box, editing, touched: true }), 'allowed');
	assert.equal(privateDataOf({ ...box, editing, allowed: 'any' }), undefined);

	const may = { ...editing, private_data: 'allowed' as const };
	assert.equal(privateDataOf({ ...box, editing: may }), undefined);
	// The server drops it with the address, and the box in view has said it again
	assert.equal(privateDataOf({ ...box, editing: may, moved: true }), 'allowed');
	const local = { location: 'local' } as ModelConnection;
	assert.equal(privateDataOf({ ...box, editing: local }), 'allowed', 'it was local and is not now');
});
