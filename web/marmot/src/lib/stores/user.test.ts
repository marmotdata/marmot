import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { beforeEach, mock, test } from 'node:test';
import { get } from 'svelte/store';

// The stores run as they are, with SvelteKit's modules and the browser stood in for.
const kit: Record<string, string> = {
	'$app/env': 'export const browser = true;',
	'$app/navigation': 'export const goto = () => globalThis.wentTo?.();',
	'$app/paths': 'export const resolve = (path) => path;'
};
registerHooks({
	resolve(specifier, context, next) {
		if (kit[specifier])
			return {
				url: `data:text/javascript,${encodeURIComponent(kit[specifier])}`,
				shortCircuit: true
			};
		return next(specifier === './stores/auth' ? './stores/auth.ts' : specifier, context);
	}
});

const kept = new Map<string, string>();
const page = { visibilityState: 'visible' };
Object.assign(globalThis, {
	localStorage: {
		getItem: (key: string) => kept.get(key) ?? null,
		setItem: (key: string, value: string) => void kept.set(key, value),
		removeItem: (key: string) => void kept.delete(key)
	},
	document: page,
	window: {
		location: { pathname: '/query' },
		matchMedia: () => ({ matches: false, addEventListener: () => {} })
	}
});

const { auth } = await import('./auth.ts');
const { userProfile } = await import('./user.ts');
const { myAccess, loadMyAccess, pageOpens } = await import('../iam/myAccess.ts');

const MINUTE = 60_000;
const GAP = 10_000;
let issued = 0;
const token = (sub: string, roles: string[], permissions: string[] = []) =>
	`h.${btoa(JSON.stringify({ sub, roles, permissions, jti: ++issued }))}.s`;
const person = (id: string, roles: Record<string, string[]>) => ({
	id,
	username: id,
	name: id,
	roles: Object.entries(roles).map(([name, held]) => ({
		name,
		permissions: held.map((key) => ({
			resource_type: key.split(':')[0],
			action: key.split(':')[1]
		}))
	}))
});
const user = { user: ['assets:view'] };
const admin = { admin: ['assets:view', 'assets:query'] };

let asked = 0;
let answer: () => Promise<Response>;
const says = (body: unknown, status = 200) => {
	answer = async () => new Response(JSON.stringify(body), { status });
};
globalThis.fetch = (async () => {
	asked++;
	return answer();
}) as typeof fetch;
const settle = async () => {
	for (let i = 0; i < 20; i++) await Promise.resolve();
	await new Promise((done) => setImmediate(done));
};
/** The tab comes back to sight, long enough since the last time. */
async function comeBack() {
	mock.timers.tick(GAP + 1);
	userProfile.refresh();
	await settle();
}
const canQuery = () => auth.hasPermission('assets', 'query');

mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.UTC(2026, 11, 29) });

beforeEach(async () => {
	auth.clearToken();
	page.visibilityState = 'visible';
	mock.timers.tick(10 * MINUTE);
	auth.setToken(token('ann', ['user'], ['assets:view']));
	await loadMyAccess();
	asked = 0;
});

test('what the token said holds until the server has answered', () => {
	assert.equal(auth.hasPermission('assets', 'view'), true);
	assert.equal(canQuery(), false);
	assert.equal(auth.hasRole('user'), true);
});

test('a role given shows once the tab is back, and one taken away goes when another page opens', async () => {
	says(person('ann', admin));
	await comeBack();
	assert.equal(canQuery(), true);
	assert.equal(auth.hasRole('admin'), true);
	assert.equal(get(myAccess).admin, true);
	assert.ok(get(myAccess).root.has('assets:query'));

	let told = 0;
	const stop = myAccess.subscribe(() => told++);
	says(person('ann', user));
	await comeBack();
	assert.equal(canQuery(), true, 'the open page keeps what it has');
	assert.equal(get(myAccess).admin, true);
	assert.equal(told, 1, 'and hears nothing of it');
	auth.setToken(token('ann', ['user'], ['assets:view']));
	assert.equal(canQuery(), true, 'also when they confirm who they are meanwhile');
	stop();
	pageOpens();
	assert.equal(canQuery(), false);
	assert.equal(auth.hasRole('admin'), false);
	assert.equal(get(myAccess).admin, false);

	says(person('ann', {}));
	await comeBack();
	pageOpens();
	assert.equal(auth.hasPermission('assets', 'view'), false, 'no role at all is an answer too');
});

test('the same answer again tells pages nothing', async () => {
	says(person('ann', user));
	let told = 0;
	const stop = myAccess.subscribe(() => told++);
	await comeBack();
	await comeBack();
	stop();
	assert.equal(asked, 2);
	assert.equal(told, 1, 'only on subscribing');
});

test('a failed, refused or broken answer changes nothing and signs nobody out', async () => {
	says(person('ann', admin));
	await comeBack();
	const signedInWith = auth.getToken();
	const failures: (() => Promise<Response>)[] = [
		async () => new Response('{}', { status: 500 }),
		async () => new Response('{}', { status: 401 }),
		async () => new Response('{}', { status: 403 }),
		async () => new Response('<html>'),
		async () => Promise.reject(new TypeError('offline'))
	];
	for (const failure of failures) {
		answer = failure;
		await comeBack();
		assert.equal(canQuery(), true);
		assert.equal(auth.getToken(), signedInWith);
	}
	assert.equal(asked, 6);
});

test('coming back often asks once in ten seconds, and the last time is not forgotten', async () => {
	says(person('ann', user));
	await comeBack();
	says(person('ann', admin));
	userProfile.refresh();
	userProfile.refresh();
	await settle();
	assert.equal(asked, 1);
	assert.equal(canQuery(), false);
	mock.timers.tick(GAP);
	await settle();
	assert.equal(asked, 2);
	assert.equal(canQuery(), true);
});

test('a tab out of sight does not ask', async () => {
	says(person('ann', user));
	await comeBack();
	userProfile.refresh();
	page.visibilityState = 'hidden';
	mock.timers.tick(MINUTE);
	await settle();
	assert.equal(asked, 1);
});

test('one role swapped for another gives the new one at once and keeps the old until another page opens', async () => {
	says(person('ann', { user: ['assets:view'], writer: ['glossary:manage'] }));
	await comeBack();
	says(person('ann', { user: ['assets:view'], analyst: ['assets:query'] }));
	await comeBack();
	assert.equal(canQuery(), true);
	assert.equal(auth.hasPermission('glossary', 'manage'), true);
	pageOpens();
	assert.equal(canQuery(), true);
	assert.equal(auth.hasPermission('glossary', 'manage'), false);
});

test('signing out forgets it, also when an answer is still on its way', async () => {
	says(person('ann', admin));
	await comeBack();
	let arrive = (_: Response) => {};
	answer = () => new Promise((done) => (arrive = done));
	await comeBack();
	auth.clearToken();
	arrive(new Response(JSON.stringify(person('ann', admin))));
	await settle();
	assert.equal(canQuery(), false);
	assert.equal(get(myAccess).admin, false);
	assert.equal(get(userProfile), null);
	assert.equal(kept.has('user-profile'), false);
	asked = 0;
	await comeBack();
	assert.equal(asked, 0, 'nobody signed in, nobody to ask about');
});

test('another person gets nothing of the one before', async () => {
	says(person('ann', admin));
	await comeBack();
	let arrive = (_: Response) => {};
	answer = () => new Promise((done) => (arrive = done));
	await comeBack();
	auth.setToken(token('bob', ['user'], ['assets:view']));
	assert.equal(canQuery(), false);
	assert.equal(get(userProfile), null);
	assert.equal(kept.has('user-profile'), false);
	arrive(new Response(JSON.stringify(person('ann', admin))));
	await settle();
	assert.equal(canQuery(), false);
	assert.equal(get(userProfile), null);
});

test('signing in again as the same person goes by the new token, and keeps their name', async () => {
	says(person('ann', user));
	await comeBack();
	auth.setToken(token('ann', ['admin'], ['assets:view', 'assets:query']));
	assert.equal(canQuery(), true);
	assert.equal(get(myAccess).admin, true);
	assert.equal(get(userProfile)?.name, 'ann');
	assert.equal(JSON.parse(kept.get('user-profile') ?? '{}').roles, undefined);
});
