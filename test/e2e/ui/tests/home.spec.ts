import { expect, test, type Page } from '@playwright/test';
import { bare, company, insideOf } from '../../../../web/marmot/src/lib/land/testing/made.ts';
import { checkA11y } from './a11y';

// The land is drawn from made-up answers here, so that every state can be shown on any Marmot. What the server counts is tested where it counts it.
// health is the server's answer to what sources say is wrong; without one no source is read.
async function land(page: Page, body: ReturnType<typeof company> | object | null, health: object = { state: 'not_read', statements: [], total: 0 }) {
	const seen = { asked: 0, body: body as ReturnType<typeof company> | null };
	await page.route('**/api/v1/health-statements*', (route) => route.fulfill({ json: health }));
	await page.route(/\/api\/v1\/land(\/|\?|$)/, (route) => {
		const id = /land\/([^?]+)/.exec(route.request().url())?.[1];
		if (!id) seen.asked++;
		const found = id && seen.body ? insideOf(seen.body, decodeURIComponent(id)) : seen.body;
		if (!id && route.request().headers()['if-none-match'] === '"as it was"') return route.fulfill({ status: 304 });
		return found ? route.fulfill({ json: found, headers: { ETag: '"as it was"' } }) : route.fulfill({ status: 404, json: { error: 'Place not found' } });
	});
	// The setup list is no part of what is tested
	await page.addInitScript(() => localStorage.setItem('marmot.home.setup-hidden', '1'));
	return seen;
}

const region = (page: Page) => page.getByRole('region', { name: 'What Marmot knows' });
const place = (page: Page, name: string) => region(page).getByRole('link', { name: new RegExp(`^${name} `) });

test('Home draws the places, and a person goes in and back', async ({ page }) => {
	await land(page, company());
	await page.goto('/');
	await expect(region(page).getByText('Most depends on Orders, Customers, and Payments.')).toBeVisible();
	await expect(region(page).getByRole('button', { name: '68 Wrong now' })).toBeVisible();
	await checkA11y(page, '/ with the land');

	await place(page, 'Orders').hover();
	await expect(region(page).getByText('45,811 things elsewhere depend on it, most in Payments and Delivery.')).toBeVisible();
	await place(page, 'Orders').click();
	await expect(page).toHaveURL(/\/\?land=p0$/);
	await expect(region(page).getByRole('heading', { name: 'Orders' })).toBeVisible();
	await expect(place(page, '“Refunds”')).toBeVisible();
	await page.goBack();
	await expect(page).toHaveURL(/\/$/);
	await expect(place(page, 'Orders')).toBeVisible();
});

test('the land can be walked by keyboard', async ({ page }) => {
	await land(page, company());
	await page.goto('/');
	await expect(place(page, 'Orders')).toBeVisible();
	await place(page, 'Orders').focus();
	await page.keyboard.press('ArrowRight');
	await expect(place(page, 'Orders')).not.toBeFocused();
	await expect(region(page).locator('[data-at]:focus')).toHaveCount(1);
	await place(page, 'Orders').focus();
	await page.keyboard.press('Enter');
	await expect(region(page).getByRole('heading', { name: 'Orders' })).toBeVisible();
	await expect(region(page).locator('[data-at]:focus')).toHaveCount(1);
});

test('the same numbers can be read as a list', async ({ page }) => {
	await land(page, company());
	await page.goto('/');
	await region(page).getByRole('button', { name: 'Read as a list' }).click();
	const table = region(page).getByRole('grid', { name: 'What Marmot knows' });
	await expect(table.getByRole('row', { name: /Orders 21,790 45,811/ })).toBeVisible();
	await checkA11y(page, '/ with the land as a list');
	await table.getByRole('link', { name: 'Orders' }).click();
	await expect(page).toHaveURL(/\/\?land=p0$/);
});

test('what nobody read is said to be unread, and is no nought', async ({ page }) => {
	await land(page, bare(company()));
	await page.goto('/');
	await expect(region(page).getByText('Nothing read says what depends on these yet')).toBeVisible();
	await expect(region(page).getByText("Health isn't read here yet")).toBeVisible();
	await expect(region(page).getByRole('button', { name: /Wrong now|New today|Not understood/ })).toHaveCount(0);
	await place(page, 'Orders').hover();
	await expect(region(page).getByText('Orders holds 21,790 things.', { exact: true })).toBeVisible();
	await region(page).getByRole('button', { name: 'Read as a list' }).click();
	await expect(region(page).getByRole('columnheader', { name: 'Things' })).toBeVisible();
	await expect(region(page).getByRole('columnheader', { name: 'Depend on it' })).toHaveCount(0);
});

test('a handful of things is a table, and nothing at all is neither', async ({ page }) => {
	const few = bare(company());
	const seen = await land(page, { ...few, things: 30, places: few.places.slice(0, 2), more: undefined, unsorted: undefined });
	await page.goto('/');
	await expect(region(page).getByRole('grid')).toBeVisible();
	await expect(region(page).getByText('Marmot draws these as a land once there are more places to walk between.')).toBeVisible();
	await expect(region(page).locator('canvas')).toHaveCount(0);
	seen.body = null;
	await page.reload();
	await expect(page.getByRole('heading', { name: 'Jump back in' })).toBeVisible();
	await expect(region(page)).toHaveCount(0);
});

test('health is told in the words of what was read, and never as a promise', async ({ page }) => {
	const ago = new Date(Date.now() - 10 * 60 * 1000).toISOString();
	const line = async (health: object) => {
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await land(page, bare(company()), health);
		await page.goto('/');
		await expect(place(page, 'Orders')).toBeVisible();
	};
	await line({ state: 'nothing_reported', read_at: ago, statements: [], total: 0 });
	await expect(region(page).getByText('Nothing reported wrong', { exact: true })).toBeVisible();
	await line({ state: 'not_known', read_at: ago, statements: [], total: 0 });
	await expect(region(page).getByText("What is wrong isn't known now, last read 10 minutes ago")).toBeVisible();
	await line({ state: 'wrong', read_at: ago, statements: [], total: 3 });
	await expect(region(page).getByText('3 reported wrong', { exact: true })).toBeVisible();
	await expect(region(page).getByText("Health isn't read here yet")).toHaveCount(0);
});

test('somebody who sees more than can be grouped is told so and sent to Discover', async ({ page }) => {
	await land(page, { state: 'too_many', things: 0, places: [] });
	await page.goto('/');
	await expect(page.getByText('You can see too many things here to group them into places.')).toBeVisible();
	await page.getByRole('link', { name: 'Find them in Discover' }).click();
	await expect(page).toHaveURL(/\/discover/);
});

test('a place that is gone leads back to the whole', async ({ page }) => {
	await land(page, company());
	await page.goto('/?land=gone');
	await expect(place(page, 'Orders')).toBeVisible();
	await expect(page).toHaveURL(/\/$/);
});

test('the land asks again while it is looked at, and never under a hand or beside the open chat', async ({ page }) => {
	await page.clock.install();
	const seen = await land(page, company());
	await page.goto('/');
	await expect(place(page, 'Orders')).toBeVisible();
	const asked = seen.asked;
	await place(page, 'Orders').hover();
	await page.clock.runFor('05:00');
	expect(seen.asked).toBe(asked);
	await page.mouse.move(2, 2);
	await page.clock.runFor('02:00');
	await expect.poll(() => seen.asked).toBe(asked + 1);
	await expect(place(page, 'Orders')).toBeVisible();
	await page.getByRole('button', { name: 'Ask Marmot', exact: true }).click();
	await page.clock.runFor('05:00');
	expect(seen.asked).toBe(asked + 1);
});

test.describe('on a phone', () => {
	test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

	test('the first touch tells and the second goes in', async ({ page }) => {
		await land(page, company());
		await page.goto('/');
		await place(page, 'Orders').tap();
		await expect(region(page).getByText('45 wrong now.')).toBeVisible();
		await expect(region(page).getByRole('link', { name: 'Go in' })).toBeVisible();
		await expect(page).toHaveURL(/\/$/);
		await place(page, 'Orders').tap();
		await expect(page).toHaveURL(/\/\?land=p0$/);
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	});
});

test.describe('beside the chat', () => {
	// The answer is made up, as a test may ask no model. How a real one comes to be is tested in the assistant.
	async function answered(page: Page, named?: string[]) {
		const said = [
			{ id: 1, role: 'user', body: { text: 'Why is refunds late?' }, created_at: '2026-12-30T09:00:00Z' },
			{ id: 2, role: 'step', body: { tool: 'answer', label: 'answer', status: 'ok', ...(named && { named }) }, created_at: '2026-12-30T09:00:01Z' },
			{ id: 3, role: 'assistant', body: { text: 'It is late because load_payouts failed.' }, created_at: '2026-12-30T09:00:02Z' },
		];
		await page.route('**/api/v1/assistant/conversations/late', (route) => route.fulfill({ json: { id: 'late', title: 'Refunds', created_at: said[0].created_at, updated_at: said[2].created_at, messages: said, actions: [] } }));
		const asked: string[] = [];
		await page.route('**/api/v1/land/where?*', (route) => {
			asked.push(new URL(route.request().url()).searchParams.get('ids') ?? '');
			return route.fulfill({ json: { things: [{ id: 'cause', place: 'p2', inner: 'p2-1' }, { id: 'refunds', place: 'p0' }] } });
		});
		return asked;
	}
	const lit = (page: Page) => region(page).locator('a.lit');

	test('the land lights where the things of the answer lie, on every level, until the chat is closed', async ({ page }) => {
		await land(page, company());
		const asked = await answered(page, ['cause', 'hidden', 'refunds']);
		await page.goto('/?ask=late');
		await expect(page.getByText('It is late because load_payouts failed.')).toBeVisible();
		await expect(lit(page)).toHaveCount(2);
		await expect(place(page, 'Orders')).toHaveClass(/\blit\b/);
		expect(asked).toEqual(['cause,hidden,refunds']);

		await page.goto('/?land=p2&ask=late');
		await expect(lit(page)).toHaveCount(1);
		await page.getByRole('button', { name: 'Close', exact: true }).click();
		await expect(lit(page)).toHaveCount(0);
	});

	test('an answer that names nothing leaves the land as it is', async ({ page }) => {
		await land(page, company());
		const asked = await answered(page);
		await page.goto('/?ask=late');
		await expect(page.getByText('It is late because load_payouts failed.')).toBeVisible();
		await expect(place(page, 'Orders')).toBeVisible();
		await expect(lit(page)).toHaveCount(0);
		expect(asked).toEqual([]);
	});

	test('on a phone the chat stands alone', async ({ page }) => {
		await page.setViewportSize({ width: 390, height: 844 });
		await land(page, company());
		await answered(page, ['cause', 'refunds']);
		await page.goto('/?ask=late');
		await expect(page.getByText('It is late because load_payouts failed.')).toBeVisible();
		expect(await page.evaluate(() => document.elementFromPoint(195, 500)?.closest('.land'))).toBeNull();
	});
});
