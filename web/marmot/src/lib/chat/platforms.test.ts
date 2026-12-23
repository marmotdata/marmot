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

const { channelLabel, platformOf, platforms, slackManifest, tokenFields, tokenProblem } =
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

test('the Slack link carries the same manifest as the one to copy', () => {
	const href = platformOf('slack')!.steps[0].link!.href;
	const manifest = JSON.parse(new URL(href).searchParams.get('manifest_json')!);
	assert.deepEqual(manifest, JSON.parse(slackManifest));
	assert.equal(manifest.settings.socket_mode_enabled, true);
});

test('a channel is named as its platform writes it', () => {
	assert.equal(channelLabel('slack', 'data-help'), '#data-help');
	assert.equal(channelLabel('telegram', 'Homelab'), 'Homelab');
	assert.equal(channelLabel('matrix', 'room'), 'room');
});
