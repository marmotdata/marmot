import assert from 'node:assert/strict';
import { test } from 'node:test';
import { pageContext } from './pageContext.ts';

function contextOf(route: string, params: Record<string, string>, path: string) {
	const { kind, id } = pageContext(route, params, new URL(path, 'https://marmot.example.com'), 'x');
	return { kind, id };
}

test('an agent page says which agent, and a run which run', () => {
	assert.deepEqual(contextOf('/agents', {}, '/agents'), { kind: 'agents', id: undefined });
	assert.deepEqual(contextOf('/agents/[id]', { id: 'a1' }, '/agents/a1'), {
		kind: 'agent',
		id: 'a1'
	});
	assert.deepEqual(
		contextOf('/agents/[id]/runs/[runId]', { id: 'a1', runId: 'r1' }, '/agents/a1/runs/r1'),
		{ kind: 'agent run', id: 'r1' }
	);
});
