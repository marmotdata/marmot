import { expect, test, type Page } from '@playwright/test';
import { company, insideOf } from '../../../../web/marmot/src/lib/land/testing/made.ts';
import { checkA11y } from './a11y';
import { pageText, permissionPattern } from './fixtures';

// What Home shows of what Marmot learns. The answers are made up here, so that every moment can be shown and held. That the server tells only what runs and what this person may see is tested where it does so.

type Json = Record<string, unknown>;
const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString();
const table = (name: string) => `mrn://asset/table/kelp/${name}`;
const nothing: Json = { working: false, now: [], things: 0, links: 0, contained: 0, between_systems: 0, joins: { proved: 0 }, counted: 0, replaces: 0, newest: [], to_confirm: [] };
const join = { what: 'join', of: 'parts', id: 'a', mrn: table('parts'), with: 'colours', with_id: 'b', with_mrn: table('colours'), columns: ['color_id'], to_columns: ['id'], values: 131, values_found: 131, standing: 'fact', at: ago(60) };
const guess = (of: string, may = true) => ({ what: 'repeats', of, id: of, mrn: table(of), columns: ['kind'], standing: 'likely', at: ago(90), line: `line-${of}`, may_confirm: may });
const some: Json = { ...nothing, things: 1204, links: 214, joins: { proved: 12 }, last_learned_at: ago(2 * 60 * 60), newest: [join, { ...join, what: 'replaces', of: 'parts_new', with: 'parts_old', standing: 'likely', at: ago(3 * 60 * 60) }] };
const comparing = { doing: 'joining', of: 'parts', id: 'a', mrn: table('parts'), with: 'colours', with_id: 'b', with_mrn: table('colours') };

const drive = { id: 'd1', plugin_id: 'googledrive', name: 'Google Drive', things: 1340, from: ['Jira'], hosts: ['docs.google.com'], readable: 212 };

async function home(page: Page, learned: Json, body: object = company()) {
	const seen = { learned, asked: 0, where: [] as string[], sent: [] as string[], refuse: false };
	await page.route('**/api/v1/health-statements*', (route) => route.fulfill({ json: { state: 'not_read', statements: [], total: 0 } }));
	await page.route(/\/api\/v1\/land(\/|\?|$)/, (route) => {
		const id = /land\/([^?]+)/.exec(route.request().url())?.[1];
		return route.fulfill({ json: id ? insideOf(company(), decodeURIComponent(id)) : body });
	});
	await page.route('**/api/v1/land/where?*', (route) => {
		seen.where.push(new URL(route.request().url()).searchParams.get('ids') ?? '');
		return route.fulfill({ json: { things: [{ id: 'a', place: 'p0' }, { id: 'b', place: 'p3' }] } });
	});
	await page.route('**/api/v1/home/learned', (route) => {
		seen.asked++;
		return route.fulfill({ json: seen.learned });
	});
	await page.route(/\/api\/v1\/assets\/(readings|meters)$/, (route) => {
		const of = route.request().url().split('/').at(-1);
		const repeats = [{ id: `line-${of}`, value: { value: 'everything' }, same: [{ column: 'value', periods: 15, of: 15 }], grain: 'year', guess: true, checked_at: ago(90), source: 'kelp' }];
		return route.fulfill({ json: { id: of, name: of, column_facts: [{ id: 'f', column: 'kind', rows: 720, empty: 0, checked_at: ago(90), source: 'kelp', repeats }] } });
	});
	await page.route('**/api/v1/ingestion/suggestions/*', (route) => {
		seen.sent.push(`${route.request().method()} ${new URL(route.request().url()).pathname.split('/ingestion')[1]}`);
		return seen.refuse ? route.fulfill({ status: 500, json: { error: 'broken' } }) : route.fulfill({ status: 204 });
	});
	await page.route('**/api/v1/assets/table-facts/**', (route) => {
		seen.sent.push(`${route.request().method()} ${new URL(route.request().url()).pathname.split('/table-facts')[1]}`);
		if (seen.refuse) return route.fulfill({ status: 500, json: { error: 'broken' } });
		// The answer stays the old one, as the server keeps it for a while
		return route.fulfill({ json: {} });
	});
	await page.addInitScript(() => localStorage.setItem('marmot.home.setup-hidden', '1'));
	return seen;
}

const region = (page: Page) => page.getByRole('region', { name: 'What Marmot knows' });
const line = (page: Page) => page.locator('.working').getByRole('button');
const drawer = (page: Page) => page.locator('mm-drawer', { hasText: 'What Marmot learned' });
const map = async (page: Page) => (await region(page).boundingBox())!.y;
const spoken = (page: Page) => page.locator('p[role="status"].mm-visually-hidden').first();

test('a Marmot that has learned nothing says nothing', async ({ page }) => {
	const seen = await home(page, nothing);
	await page.goto('/');
	await expect(region(page)).toBeVisible();
	await expect.poll(() => seen.asked).toBeGreaterThan(0);
	await expect(line(page)).toHaveCount(0);
});

test('what runs now is told beside the map, and the map stays where it is', async ({ page }) => {
	const seen = await home(page, { ...nothing, things: 1204 });
	await page.goto('/');
	await expect(region(page).getByRole('link', { name: /^Orders / })).toBeVisible();
	const before = await map(page);
	seen.learned = { ...some, working: true, now: [comparing] };
	await expect(line(page)).toHaveText(/^\s*Comparing parts with colours\s*214 links\s*12 joins proved$/);
	await expect(line(page).locator('i')).toHaveCount(1);
	expect(await map(page)).toBe(before);
	await expect.poll(() => seen.where).toEqual(['a,b']);
	await checkA11y(page, '/ while Marmot learns');
	// Where a thing lies is asked once, however long Marmot is at it, as long as the map is the same
	const asked = seen.asked;
	await expect.poll(() => seen.asked, { timeout: 15_000 }).toBeGreaterThan(asked);
	expect(seen.where).toEqual(['a,b']);

	seen.learned = some;
	await expect(line(page)).toHaveText(/^\s*Last learned 2 hours ago\s*214 links\s*12 joins proved$/, { timeout: 15_000 });
	await expect(line(page).locator('i')).toHaveCount(0);
	expect(await map(page)).toBe(before);
});

test('a phase is read out once, and not every name and number', async ({ page }) => {
	const seen = await home(page, { ...some, working: true, now: [comparing] });
	await page.goto('/');
	await expect(spoken(page)).toHaveText('Checking which tables join');
	seen.learned = { ...some, links: 215, working: true, now: [{ ...comparing, of: 'sets' }] };
	await expect(line(page)).toContainText('Comparing sets');
	await expect(spoken(page)).toHaveText('Checking which tables join');
	seen.learned = { ...some, working: true, now: [{ doing: 'counting', of: 'sets' }] };
	await expect(spoken(page)).toHaveText('Counting what is in tables');
	seen.learned = some;
	await expect(spoken(page)).toHaveText('Last learned 2 hours ago');
});

test('nothing moves for somebody who asked for that, and the words stay', async ({ page }) => {
	await page.emulateMedia({ reducedMotion: 'reduce' });
	await home(page, { ...some, working: true, now: [comparing] });
	await page.goto('/');
	// The line is drawn anew once the map stands, and what was found of it before is no longer on the page
	await expect(region(page).getByRole('link', { name: /^Orders / })).toBeVisible();
	await expect(line(page)).toContainText('Comparing parts with colours');
	expect(await line(page).locator('i').evaluate((el) => getComputedStyle(el).animationName)).toBe('none');
	expect(await page.evaluate(() => document.getAnimations().filter((a) => a.playState === 'running').length)).toBe(0);
});

test('the server is asked ever more seldom while nothing changes, and not at all in a hidden tab', async ({ page }) => {
	await page.clock.install();
	const seen = await home(page, some);
	await page.goto('/');
	await expect(line(page)).toBeVisible();
	await page.clock.runFor('10:00');
	// 5, 10, 20, 40, 80 and then every 120 seconds, where every five seconds would be 120 times
	expect(seen.asked).toBeLessThan(12);
	const hide = (hidden: boolean) =>
		page.evaluate((h) => {
			Object.defineProperty(document, 'hidden', { configurable: true, get: () => h });
			Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (h ? 'hidden' : 'visible') });
			document.dispatchEvent(new Event('visibilitychange'));
		}, hidden);
	await hide(true);
	const asked = seen.asked;
	await page.clock.runFor('10:00');
	expect(seen.asked).toBe(asked);
	await hide(false);
	await expect.poll(() => seen.asked).toBe(asked + 1);
});

test('what cannot be asked is not said to run', async ({ page }) => {
	await home(page, { ...some, working: true, now: [comparing] });
	await page.goto('/');
	await expect(line(page)).toContainText('Comparing');
	await page.route('**/api/v1/home/learned', (route) => route.fulfill({ status: 503, json: { error: 'away' } }));
	await expect(line(page)).toHaveText(/^\s*Last learned 2 hours ago/);
});

test('behind it stands what was learned, with what a person can settle first', async ({ page }) => {
	const seen = await home(page, { ...some, to_confirm: [guess('readings'), guess('meters')] });
	await page.goto('/');
	await expect(line(page)).toContainText('2 to confirm');
	// Beside that nothing says that nothing waits
	const none = page.getByText('Nothing waits for you.');
	await expect(none).toHaveCount(0);
	const before = await map(page);
	await line(page).press('Enter');
	const open = drawer(page);
	await expect(open.getByRole('heading', { level: 3 })).toHaveText(['Where a person can help', 'Lately']);
	await expect(open.getByText('readings may hold the same thing twice, by kind')).toBeVisible();
	await expect(open.getByText('The rows where kind is everything look like a total of all the others, in 15 of 15 years')).toHaveCount(2);
	await expect(open.getByText('parts joins to colours by color_id, all 131 values match')).toBeVisible();
	await expect(open.getByRole('link', { name: 'colours' })).toHaveAttribute('href', '/discover/table/kelp/colours');
	await expect(open.getByText('Likely, 3 hours ago')).toBeVisible();
	await checkA11y(page, '/ with what Marmot learned');

	seen.refuse = true;
	await open.getByRole('button', { name: "That's right" }).first().click();
	await expect(open.getByText('That could not be saved. Try again.')).toBeVisible();
	await expect(open.getByRole('button', { name: "That's right" })).toHaveCount(2);
	seen.refuse = false;
	await open.getByRole('button', { name: "That's right" }).first().click();
	await expect(open.getByRole('button', { name: "That's right" })).toHaveCount(1);
	await expect(open.getByRole('button', { name: "That's right" })).toBeFocused();
	await expect(open.getByText('That could not be saved. Try again.')).toHaveCount(0);
	await open.getByRole('button', { name: 'Not right' }).click();
	await expect(open.getByText('Where a person can help')).toHaveCount(0);
	expect(seen.sent).toEqual(['PUT /readings/line-readings/right', 'PUT /readings/line-readings/right', 'DELETE /meters/line-meters']);
	await page.keyboard.press('Escape');
	await expect(open).toHaveCount(0);
	await expect(line(page)).toBeFocused();
	await expect(line(page)).not.toContainText('to confirm');
	await expect(none).toBeVisible();
	expect(await map(page)).toBe(before);
});

test('a join that may be chance is asked about in a sentence, and settled with one press', async ({ page }) => {
	const ask = (id: string, more: Json) => ({ ...join, id, line: `line-${id}`, standing: 'likely', doubt: 'counts_up', may_confirm: true, ...more });
	const lines = { of: 'order_lines', mrn: table('order_lines'), with: 'orders', with_mrn: table('orders'), columns: ['order_id'], values: 6000, values_found: 6000 };
	const said = { ...join, confirmed: { by: 'Ada', at: ago(60) } };
	const seen = await home(page, { ...some, newest: [said], to_confirm: [ask('l', lines), ask('p', { of: 'visits', columns: ['passport_id'], values: undefined, values_found: undefined }), ask('s', { of: 'states', doubt: 'few', values: 3, values_found: 3 })] });
	await page.goto('/');
	await expect(line(page)).toContainText('3 to confirm');
	await line(page).click();
	const open = drawer(page);
	await expect(open.getByText('order_lines probably joins to orders by order_id')).toBeVisible();
	await expect(open.getByText('All 6,000 values match, but both columns only count up, so it could be chance')).toBeVisible();
	await expect(open.getByText('The values match, but both columns only count up, so it could be chance')).toBeVisible();
	await expect(open.getByText('All 3 values match, but there are so few that it could be chance')).toBeVisible();
	await expect(open.getByText(/^Confirmed by Ada, 1 minute ago$/)).toBeVisible();
	await checkA11y(page, '/ with joins to confirm');
	await open.getByRole('button', { name: "That's right" }).first().click();
	await expect(open.getByText('order_lines probably joins')).toHaveCount(0);
	await open.getByRole('button', { name: 'Not right' }).first().click();
	await expect(open.getByRole('button', { name: "That's right" })).toHaveCount(1);
	expect(seen.sent).toEqual(['PUT /l/line-l/right', 'DELETE /p/line-p']);
});

test('the table itself says which of its joins is a guess, who settled it and what was found since', async ({ page, request }) => {
	const name = `join_guess_${Date.now()}`;
	const mrn = `mrn://asset/table/kelp/${name}`;
	const key = { 'X-API-Key': process.env.MARMOT_API_KEY ?? '' };
	const made = await request.post('/api/v1/assets', { headers: key, data: { name, mrn, type: 'Table', providers: ['Kelp'], schema: { columns: JSON.stringify([{ column_name: 'id', data_type: 'integer' }, { column_name: 'order_id', data_type: 'integer' }]) } } });
	expect(made.ok(), await made.text()).toBe(true);
	const { id } = (await made.json()) as { id: string };
	try {
		const guess = { id: 'j1', columns: ['order_id'], to: 'shop.orders', to_mrn: table('orders'), to_columns: ['id'], values: 6000, values_found: 6000, why: '', guess: true, doubt: 'counts_up', checked_at: ago(90), source: 'kelp' };
		const settled = { ...guess, guess: undefined, doubt: undefined, confirmed: { by: 'Ada', at: ago(1) } };
		const facts = (joins: Json[], off: Json[] = []) => ({ column_facts: [], joins, tested_keys: [], table_facts: off.length ? { turned_off: off } : undefined });
		await page.route(new RegExp(`/api/v1/assets/lookup[?]|/api/v1/assets/${id}$`), async (route) => {
			const res = await route.fetch();
			const body = (await res.json()) as Json;
			return route.fulfill({ response: res, json: body.id === id ? { ...body, ...facts([guess]) } : body });
		});
		const sent: string[] = [];
		await page.route('**/api/v1/assets/table-facts/**', (route) => {
			const said = `${route.request().method()} ${new URL(route.request().url()).pathname.split(`${id}/`)[1]}`;
			sent.push(said);
			if (said === 'DELETE j1') return route.fulfill({ json: facts([], [{ id: 'j1', columns: ['order_id'], by: 'Ada', at: ago(1) }]) });
			return route.fulfill({ json: facts([said === 'PUT j1/right' ? { ...settled, values_found: 40, against: true } : guess]) });
		});
		await page.goto(`/discover/table/kelp/${name}?tab=schema`);
		await expect(page.getByText(/^a guess, counted by Marmot, /)).toBeVisible();
		await page.getByText('order_id', { exact: true }).first().click();
		await expect(page.getByText("Both columns only count up, so this could be chance. It's a guess that Ask Marmot and agents aren't told.")).toBeVisible();
		await checkA11y(page, 'a table with a join to confirm');
		await page.getByRole('button', { name: "That's right" }).click();
		await expect(page.getByText(/^Confirmed by Ada, /)).toBeVisible();
		await expect(page.getByText("What Marmot found since then doesn't fit this. Check whether it still holds.")).toBeVisible();
		await expect(page.getByText('40 of 6,000 values in this column are in shop.orders.')).toBeVisible();
		await page.getByRole('button', { name: 'Not right' }).click();
		await page.getByRole('button', { name: 'Undo' }).click();
		await expect(page.getByRole('button', { name: "That's right" })).toBeVisible();
		expect(sent).toEqual(['PUT j1/right', 'DELETE j1', 'PUT j1']);
	} finally {
		await request.delete(`/api/v1/assets/${id}`, { headers: key });
	}
});

test('somebody who may not settle it is shown it without a button', async ({ page }) => {
	await home(page, { ...some, to_confirm: [guess('readings', false)] });
	await page.goto('/');
	await expect(page.getByText('Nothing waits for you.')).toBeVisible();
	await line(page).click();
	await expect(drawer(page).getByRole('link', { name: 'readings' })).toBeVisible();
	await expect(drawer(page).getByText(/in 15 of 15 years/)).toBeVisible();
	await expect(drawer(page).getByRole('button', { name: /right/ })).toHaveCount(0);
	expect((await pageText(page)).match(permissionPattern) ?? []).toEqual([]);
});

test('a source that would help stands first, and leads to connecting it', async ({ page }) => {
	await home(page, { ...some, to_confirm: [guess('readings')], would_help: drive });
	await page.goto('/');
	await expect(line(page)).toContainText('1 to confirm');
	await expect(line(page)).toContainText('1 would help');
	await line(page).click();
	const first = drawer(page).getByRole('listitem').first();
	await expect(first).toContainText('1,340 things from Jira link to docs.google.com');
	await expect(first).toContainText('Connect Google Drive and Marmot can read up to 212 of what they point at');
	await expect(first.getByRole('button', { name: "Don't suggest" })).toBeVisible();
	await checkA11y(page, '/ with a source that would help');
	await first.getByText('Connect', { exact: true }).click();
	await expect(page).toHaveURL(/\/pipelines\/new\?plugin=googledrive$/);
});

test('a source that is refused goes at once and stays gone', async ({ page }) => {
	const seen = await home(page, { ...some, to_confirm: [guess('readings')], would_help: { ...drive, from: undefined } });
	await page.goto('/');
	await line(page).click();
	const open = drawer(page);
	const about = open.getByText('1,340 things link to docs.google.com');
	await expect(about).toBeVisible();
	seen.refuse = true;
	await open.getByRole('button', { name: "Don't suggest" }).click();
	await expect(open.getByText('That could not be saved. Try again.')).toBeVisible();
	await expect(about).toBeVisible();
	seen.refuse = false;
	await open.getByRole('button', { name: "Don't suggest" }).click();
	await expect(about).toHaveCount(0);
	await expect(open.getByRole('button', { name: "That's right" })).toBeFocused();
	expect(seen.sent).toEqual(['DELETE /suggestions/d1', 'DELETE /suggestions/d1']);
	// The server still gives the old answer
	const asked = seen.asked;
	await expect.poll(() => seen.asked, { timeout: 15_000 }).toBeGreaterThan(asked);
	await expect(about).toHaveCount(0);
	await expect(line(page)).not.toContainText('would help');
});

test('a source that would help is all there is, and asks for nothing', async ({ page }) => {
	await home(page, { ...nothing, would_help: drive });
	await page.goto('/');
	await expect(line(page)).toContainText('1 would help');
	await expect(page.getByText('Nothing waits for you.')).toBeVisible();
	await line(page).click();
	await drawer(page).getByRole('button', { name: "Don't suggest" }).click();
	await expect(line(page)).toHaveCount(0);
});

test('inside a place the way back and the line stand side by side', async ({ page }) => {
	await home(page, { ...some, working: true, now: [comparing] });
	await page.goto('/?land=p0');
	await expect(region(page).getByRole('heading', { name: 'Orders' })).toBeVisible();
	const back = (await region(page).getByRole('link', { name: 'Everything' }).boundingBox())!;
	const now = (await line(page).boundingBox())!;
	expect(now.x).toBeGreaterThan(back.x + back.width);
	expect(Math.abs(now.y + now.height / 2 - back.y - back.height / 2)).toBeLessThan(4);
});

test.describe('on a phone', () => {
	test.use({ viewport: { width: 390, height: 844 } });

	test('the line and its numbers fit, and move nothing', async ({ page }) => {
		const seen = await home(page, nothing);
		await page.goto('/');
		await expect(region(page).getByRole('link', { name: /^Orders / })).toBeVisible();
		const stage = async () => (await region(page).locator('.stage').boundingBox())!.y;
		const before = await stage();
		seen.learned = { ...some, working: true, now: [{ ...comparing, of: 'a_table_with_quite_a_long_name' }], to_confirm: [guess('readings')] };
		await expect(line(page)).toContainText('1 to confirm');
		expect(await stage()).toBe(before);
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
		await line(page).click();
		await expect(drawer(page).getByRole('button', { name: "That's right" })).toBeInViewport({ ratio: 1 });
		await checkA11y(page, '/ with what Marmot learned, on a phone');
	});

	test('a source that would help fits, with both of its buttons', async ({ page }) => {
		await home(page, { ...some, would_help: { ...drive, from: ['Confluence', 'Jira'], hosts: ['docs.google.com', 'drive.google.com'] } });
		await page.goto('/');
		await expect(line(page)).toContainText('1 would help');
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
		await line(page).click();
		await expect(drawer(page).getByText('1,340 things from Confluence and Jira link to docs.google.com and drive.google.com')).toBeInViewport({ ratio: 1 });
		await expect(drawer(page).getByRole('button', { name: "Don't suggest" })).toBeInViewport({ ratio: 1 });
		await checkA11y(page, '/ with a source that would help, on a phone');
	});
});
