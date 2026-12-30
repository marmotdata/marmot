import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { PipelineTool, PipelineTools, ToolParam } from './api.ts';
import {
	cooldownMinutes,
	draftOf,
	missing,
	paramsOf,
	selectionOf,
	undoNeeds,
	withReads,
	withTool,
	withTrigger
} from './pipelineTools.ts';

const settings = { params: { limit: 5 }, cooldown: '1h0m0s' };
const pipeline = {
	tools: [
		{ name: 'read', on: true },
		{ name: 'put', on: false }
	],
	triggers: [
		{ name: 'high', on: true, settings },
		{ name: 'low', on: false }
	]
} as unknown as PipelineTools;

test('switching one thing sends everything else back as it was', () => {
	const now = selectionOf(pipeline);
	assert.deepEqual(now, { tools: ['read'], triggers: { high: settings } });
	assert.deepEqual(withTool(now, 'put', true), {
		tools: ['read', 'put'],
		triggers: { high: settings }
	});
	assert.deepEqual(withTool(now, 'read', true).tools, ['read'], 'never twice');
	assert.deepEqual(withTool(now, 'read', false).tools, []);
	assert.deepEqual(withTrigger(now, 'low', {}).triggers, { high: settings, low: {} });
	assert.deepEqual(withTrigger(now, 'high', null), { tools: ['read'], triggers: {} });
});

test('one press sets everything that reads and leaves changes and events as they were', () => {
	const tools = [
		{ name: 'logs', read_only: true },
		{ name: 'metrics', read_only: true },
		{ name: 'pause', read_only: false },
		{ name: 'restart', read_only: false }
	];
	const before = { tools: ['pause', 'logs'], triggers: { high: settings } };
	const on = withReads(before, tools, true);
	assert.deepEqual(on.tools.toSorted(), ['logs', 'metrics', 'pause']);
	assert.deepEqual(on.triggers, { high: settings });
	assert.deepEqual(withReads(on, tools, false), { tools: ['pause'], triggers: { high: settings } });
	assert.deepEqual(withReads({ tools: [], triggers: {} }, tools, true).tools, ['logs', 'metrics']);
});

test('a tool that is on says which other one undoing it needs, until that is on too', () => {
	const tool = (name: string, on: boolean, inverse?: string) =>
		({ name, on, inverse }) as unknown as PipelineTool;
	const [pause, unpause] = [tool('pause', true, 'unpause'), tool('unpause', false, 'pause')];
	assert.equal(undoNeeds(pause, [pause, unpause]), unpause);
	assert.equal(undoNeeds(unpause, [pause, unpause]), undefined, 'nothing to undo while it is off');
	assert.equal(undoNeeds(pause, [pause, tool('unpause', true)]), undefined);
	const put = tool('put', true, 'put');
	assert.equal(undoNeeds(put, [put]), undefined, 'one that undoes itself');
});

const params: ToolParam[] = [
	{ name: 'limit', description: '', type: 'int', required: true },
	{ name: 'labels', description: '', type: 'string_list' },
	{ name: 'strict', description: '', type: 'bool' }
];

test('an event keeps its settings through the form', () => {
	const values = { limit: 0, labels: ['a', 'b c'], strict: true };
	assert.deepEqual(paramsOf(params, draftOf(params, values)), values);
	assert.deepEqual(paramsOf(params, draftOf(params)), {}, 'what is empty is left out');
	assert.deepEqual(paramsOf(params, { limit: '3', labels: ' a \n\na\nb', strict: false }), {
		limit: 3,
		labels: ['a', 'b']
	});
});

test('a needed setting that is empty or no whole number is found', () => {
	assert.equal(missing(params, draftOf(params))?.name, 'limit');
	assert.equal(missing(params, { limit: 'x' })?.name, 'limit');
	assert.equal(missing(params, { limit: '1.5' })?.name, 'limit');
	assert.equal(missing(params, { limit: '0' }), undefined);
});

test('a cooldown is read in minutes', () => {
	assert.equal(cooldownMinutes('30m'), 30);
	assert.equal(cooldownMinutes('1h30m0s'), 90);
	assert.equal(cooldownMinutes('24h'), 1440);
	assert.equal(cooldownMinutes(undefined), null);
	assert.equal(cooldownMinutes('soon'), null);
});
