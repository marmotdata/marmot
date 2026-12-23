import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { test } from 'node:test';

registerHooks({
	resolve(specifier, context, next) {
		if (specifier.startsWith('$app/'))
			return { url: 'data:text/javascript,export const browser=false;', shortCircuit: true };
		return next(specifier, context);
	}
});

const { channelLabel, platformOf, platforms, platformRows, tokenFields, tokenProblem } =
	await import('./platforms.ts');

test('every platform takes three steps and one or two tokens', () => {
	assert.deepEqual(
		platforms.map((p) => p.id),
		['discord', 'slack', 'telegram']
	);
	for (const p of platforms) {
		assert.equal(p.steps.length, 3, p.id);
		assert.equal(tokenFields(p).length, p.id === 'slack' ? 2 : 1, p.id);
	}
});

test('swapped Slack tokens are caught before they are sent', () => {
	const [bot, app] = tokenFields(platformOf('slack')!);
	assert.equal(tokenProblem(bot, ' xoxb-1 '), '');
	assert.equal(tokenProblem(app, 'xapp-1'), '');
	assert.match(tokenProblem(bot, 'xapp-1'), /xoxb-/);
	assert.match(tokenProblem(app, 'xoxb-1'), /xapp-/);
	// An empty field is not yet a mistake, and other platforms' tokens have no fixed start
	assert.equal(tokenProblem(bot, ' '), '');
	assert.equal(tokenProblem(tokenFields(platformOf('discord')!)[0], 'anything'), '');
});

test('the page lists what the server offers, and keeps a bot whose platform is off offer', () => {
	const rows = (offered: string[], connected: { id: string; provider: string }[]) =>
		platformRows(
			offered.map((provider) => ({ provider })),
			connected
		).map((r) => [r.platform.id, r.connection?.id ?? null]);

	assert.deepEqual(rows(['slack'], []), [['slack', null]]);
	assert.deepEqual(rows(['telegram', 'slack'], []), [
		['telegram', null],
		['slack', null]
	]);
	// The configuration and the page may each connect a bot to one platform
	assert.deepEqual(
		rows(
			['slack', 'discord'],
			[
				{ id: 'a', provider: 'slack' },
				{ id: 'b', provider: 'slack' }
			]
		),
		[
			['slack', 'a'],
			['slack', 'b'],
			['discord', null]
		]
	);
	assert.deepEqual(rows(['slack'], [{ id: 't', provider: 'telegram' }]), [
		['slack', null],
		['telegram', 't']
	]);
	assert.deepEqual(rows(['matrix'], []), []);
});

test('only Telegram needs words about how to ask in a channel', () => {
	assert.deepEqual(
		platforms.filter((p) => p.asking).map((p) => p.id),
		['telegram']
	);
	assert.match(platformOf('telegram')!.asking!(), /\/ask/);
});

test('a channel is named as its platform writes it', () => {
	assert.equal(channelLabel('slack', 'data-help'), '#data-help');
	assert.equal(channelLabel('telegram', 'Homelab'), 'Homelab');
	assert.equal(channelLabel('matrix', 'room'), 'room');
});
