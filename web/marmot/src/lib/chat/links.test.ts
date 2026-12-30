import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { ChatLink } from './api.ts';
import { newLink, platformToLink } from './links.ts';

const link = (id: string, provider = 'slack', created_at = '2026-12-01T10:00:00Z'): ChatLink => ({
	id,
	provider,
	workspace_name: 'Alpine Retail',
	external_name: id,
	created_at
});

test('the account a code linked is told from those already there', () => {
	const had = [link('a')];
	assert.equal(newLink(had, had, 'slack'), undefined);
	assert.equal(newLink(had, [link('b'), ...had], 'slack')?.id, 'b');
	// An account linked again keeps its id
	assert.equal(newLink(had, [link('a', 'slack', '2026-12-02T10:00:00Z')], 'slack')?.id, 'a');
	// One linked elsewhere meanwhile is not what this code did
	assert.equal(newLink(had, [link('c', 'telegram'), ...had], 'slack'), undefined);
	assert.equal(newLink(had, [], 'slack'), undefined);
});

test('an address asks for a code only where one can be used', () => {
	const on = [
		{ provider: 'slack', connected: true },
		{ provider: 'discord', connected: false }
	];
	assert.equal(platformToLink('slack', on, []), 'slack');
	assert.equal(platformToLink('slack', on, [link('c', 'telegram')]), 'slack');
	assert.equal(platformToLink('slack', on, [link('a')]), '');
	assert.equal(platformToLink('discord', on, []), '');
	for (const other of [null, '', 'Slack', 'teams', 'slack&account=U1'])
		assert.equal(platformToLink(other, on, []), '');
});
