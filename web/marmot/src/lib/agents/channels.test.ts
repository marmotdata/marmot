import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';
import type { ChatDestination } from '#lib/chat/api.ts';

// One team's channels are refused to a plain member of it, as the server does
registerHooks({
	resolve(specifier, context, next) {
		if (specifier.endsWith('/chat/api.ts'))
			return {
				url: `data:text/javascript,${encodeURIComponent(`
					const d = (id, enabled = true) => ({ id, enabled });
					export const listDestinations = async () => [d('all-1'), d('all-2'), d('off', false)];
					export const listTeamDestinations = async (team) => {
						if (team === 'refused') throw new Error('403');
						return [d(team + '-1'), d(team + '-off', false)];
					};`)}`,
				shortCircuit: true
			};
		return next(specifier, context);
	}
});

const { matchChannels, matchTeams, reportChannels } = await import('./channels.ts');

test('an agent can report to the channels in use of the person’s teams', async () => {
	const ids = async (teams: string[], admin = false) =>
		(
			await reportChannels(
				teams.map((id) => ({ id })),
				admin
			)
		).map((d) => d.id);
	assert.deepEqual(await ids(['data', 'refused', 'ops']), ['data-1', 'ops-1']);
	assert.deepEqual(await ids([]), []);
	assert.deepEqual(await ids(['data'], true), ['all-1', 'all-2']);
});

test('a channel is found by its own name, its team or its workspace', () => {
	const channel = (id: string, channel_name: string, team_name: string, workspace_name?: string) =>
		({ id, channel_name, team_name, workspace_name }) as ChatDestination;
	const all = [
		channel('a', 'data-help', 'Data platform', 'Alpine Retail'),
		channel('b', 'Homelab', 'Operations')
	];
	const ids = (query: string) => matchChannels(all, query).map((d) => d.id);
	assert.deepEqual(ids(''), ['a', 'b']);
	assert.deepEqual(ids('#data'), ['a']);
	assert.deepEqual(ids('OPERA'), ['b']);
	assert.deepEqual(ids('alpine'), ['a']);
	assert.deepEqual(ids('nobody'), []);
});

test("someone's own teams are found by name", () => {
	const teams = [{ name: 'Data platform' }, { name: 'Operations' }];
	assert.deepEqual(matchTeams(teams, ' DATA '), [{ name: 'Data platform' }]);
	assert.deepEqual(matchTeams(teams, 'nobody'), []);
});
