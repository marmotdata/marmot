import { test, expect, type APIRequestContext, type Browser, type Page } from '@playwright/test';
import { api, seed, call, type Catalog } from './fixtures';
import { checkA11y } from './a11y';

let ctx: APIRequestContext;
let cat: Catalog;

test.beforeAll(async () => {
	ctx = await api();
	cat = await seed(ctx);
});

test.afterAll(async () => {
	await cat?.cleanup();
	await ctx?.dispose();
});

test('search finds the assets, the term and the team, and the kind filter narrows to terms', async ({ page }) => {
	await page.goto('/discover');
	const box = page.getByRole('combobox', { name: 'Search the catalog' });
	await box.fill(cat.word);
	await box.press('Enter');

	const results = page.getByRole('list', { name: 'Search results' });
	await expect(results.getByRole('link', { name: cat.table, exact: true })).toBeVisible();
	await expect(results.getByRole('link', { name: cat.dashboard, exact: true })).toBeVisible();
	await expect(results.getByRole('link', { name: cat.term, exact: true })).toBeVisible();
	await expect(results.getByRole('link', { name: cat.team, exact: true })).toBeVisible();
	await expect(results.getByRole('link')).toHaveCount(4);
	await checkA11y(page, '/discover search results');

	await page.getByRole('checkbox', { name: /^Glossary terms/ }).check();
	await expect(results.getByRole('link', { name: cat.term, exact: true })).toBeVisible();
	await expect(results.getByRole('link', { name: cat.table, exact: true })).toHaveCount(0);
	await expect(results.getByRole('link')).toHaveCount(1);
});

test('the asset page shows the summary, tag and MRN, and adding a tag in the page saves it', async ({ page }) => {
	await page.goto(`/discover?q=${encodeURIComponent(cat.word)}`);
	// Clicking a result opens a preview; the result's link is the asset page.
	const link = page.getByRole('list', { name: 'Search results' }).getByRole('link', { name: cat.table, exact: true });
	await expect(link).toHaveAttribute('href', `/discover/table/postgresql/${cat.table}`);
	await page.goto((await link.getAttribute('href'))!);

	await expect(page.getByRole('heading', { level: 1, name: cat.table })).toBeVisible();
	const main = page.getByRole('main');
	// The summary is drawn inside a design-system element, so it is read from the accessibility tree rather than the DOM text.
	await expect(main).toMatchAriaSnapshot(`- paragraph: Every order placed, ${cat.word}.`);
	await expect(main).toMatchAriaSnapshot(`- link "${cat.word}-gold"`);
	await expect(main).toMatchAriaSnapshot(`- code: ${cat.tableMRN}`);
	await checkA11y(page, '/discover/[type]/[service]/[name]');

	// The tag editor is slotted into a popover, so its controls are found on the page: the first Add tag button opens it and the second, inside it, saves.
	const addTag = page.getByRole('button', { name: 'Add tag', exact: true });
	await addTag.click();
	await expect(page.getByRole('dialog', { name: 'Add tag' })).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'Tag', exact: true })).toBeVisible();
	await checkA11y(page, '/discover/[type]/[service]/[name] add tag popover');
	await page.getByRole('textbox', { name: 'Tag', exact: true }).fill(`${cat.word}-added`);
	await addTag.nth(1).click();
	await expect(main).toMatchAriaSnapshot(`- link "${cat.word}-added"`);
	await expect
		.poll(async () => (await call(ctx, 'GET', `/api/v1/assets/${cat.tableID}`)).tags?.slice().sort())
		.toEqual([`${cat.word}-added`, `${cat.word}-gold`]);
});

test('a tag its source sends stays off once taken off on the page, until somebody adds it again', async ({ page }) => {
	const name = `${cat.word}_tagged`;
	const mrn = `mrn://asset/table/postgresql/${name}`;
	const from = { pipeline_name: `${cat.word}-tags`, source_name: 'e2e' };
	const run = async (...tags: string[]) => {
		const { run_id } = await call(ctx, 'POST', '/api/v1/runs/start', { ...from, config: {} });
		await call(ctx, 'POST', '/api/v1/runs/assets/batch', { ...from, run_id, assets: [{ name, mrn, type: 'Table', providers: ['PostgreSQL'], tags }] });
		await call(ctx, 'POST', '/api/v1/runs/complete', { run_id, status: 'completed' });
	};
	await run('daily', 'finance');
	const id = (await call(ctx, 'GET', `/api/v1/mrn/resolve?mrn=${encodeURIComponent(mrn)}`)).id;
	const tags = async () => (await call(ctx, 'GET', `/api/v1/assets/${id}`)).tags.slice().sort();
	try {
		await page.goto(`/discover/table/postgresql/${name}`);
		const finance = page.getByRole('link', { name: 'finance', exact: true });
		await expect(finance).toBeVisible();
		// Somebody else adds a tag while this page is open
		await call(ctx, 'POST', `/api/v1/assets/tags/${id}`, { tag: 'theirs' });
		await page.getByRole('button', { name: 'Remove finance' }).click();
		await expect(finance).toHaveCount(0);
		await expect.poll(tags).toEqual(['daily', 'theirs']);
		await run('daily', 'finance', 'new');
		await page.reload();
		await expect(page.getByRole('link', { name: 'new', exact: true })).toBeVisible();
		await expect(page.getByRole('link', { name: 'theirs', exact: true })).toBeVisible();
		await expect(finance).toHaveCount(0);

		const addTag = page.getByRole('button', { name: 'Add tag', exact: true });
		await addTag.click();
		await page.getByRole('textbox', { name: 'Tag', exact: true }).fill('finance');
		await addTag.nth(1).click();
		await expect(finance).toBeVisible();
		await run('daily', 'finance', 'new');
		await page.reload();
		await expect(finance).toBeVisible();
		expect(await tags()).toEqual(['daily', 'finance', 'new', 'theirs']);
	} finally {
		await ctx.fetch(`/api/v1/assets/${id}`, { method: 'DELETE' });
	}
});

// Opens the sign-in page signed out, with the answers a Marmot nobody administers yet gives when single sign-on lets people in.
async function newMarmot(browser: Browser, width: number, name: string, answer: 'now' | 'late' | 'never' | 'fails') {
	const context = await browser.newContext({ storageState: { cookies: [], origins: [] }, viewport: { width, height: 844 } });
	const page = await context.newPage();
	await page.route('**/auth-providers', (route) =>
		route.fulfill({ json: { enabled_providers: ['generic_oidc'], provider_names: { generic_oidc: name } } })
	);
	await page.route('**/api/v1/ui/config', async (route) => {
		if (answer === 'never') return;
		if (answer === 'fails') return route.abort();
		const response = await route.fetch();
		if (answer === 'late') await new Promise((done) => setTimeout(done, 2_500));
		await route.fulfill({ response, json: { ...(await response.json()), setup_command: 'the way to run setup-link', admin_missing: true } });
	});
	await page.goto('/login');
	return page;
}

test('a Marmot nobody administers says so beside single sign-on', async ({ browser }) => {
	const page = await newMarmot(browser, 1231, 'Pocket ID', 'now');
	await expect(page.getByRole('button', { name: 'Continue with Pocket ID' })).toBeVisible();
	await expect(page.getByText("The admin password isn't set yet")).toBeVisible();
	await expect(page.getByText('Forgotten your password?')).toHaveCount(0);
	await expect(page.getByRole('textbox', { name: 'Username' })).toBeFocused();
	await checkA11y(page, '/login before setup');
	await page.getByRole('link', { name: 'Get your setup link' }).click();
	await expect(page.getByText('the way to run setup-link')).toBeVisible();
	await shut(page);
});

// Opens an address signed out, with the answers of a Marmot nobody has set up yet.
async function notSetUp(browser: Browser, address: string, { sso = false, setup_page = 'open', claim = 0, width = 1231 }) {
	const context = await browser.newContext({ storageState: { cookies: [], origins: [] }, viewport: { width, height: 844 } });
	const page = await context.newPage();
	await page.route('**/auth-providers', (route) =>
		route.fulfill({ json: sso ? { enabled_providers: ['generic_oidc'], provider_names: { generic_oidc: 'Pocket ID' } } : { enabled_providers: [] } })
	);
	await page.route('**/api/v1/ui/config', async (route) => {
		const response = await route.fetch();
		await route.fulfill({ response, json: { ...(await response.json()), setup_command: 'the way to run setup-link', setup_required: !sso, admin_missing: true, setup_page } });
	});
	const sent: { code?: string }[] = [];
	await page.route('**/api/v1/users/setup', async (route) => {
		const body = route.request().postDataJSON();
		sent.push(body);
		await route.fulfill({ status: body.code ? 410 : claim, json: { error: 'no' } });
	});
	await page.goto(address);
	return { page, sent };
}

// The page may ask for its configuration again as it is closed, and an answer cut off half way would fail the journey.
async function shut(page: Page) {
	await page.unrouteAll({ behavior: 'ignoreErrors' });
	await page.context().close();
}

test('a new Marmot opens where the password is chosen, with and without single sign-on', async ({ browser }) => {
	for (const sso of [false, true])
		for (const address of ['/', '/discover', '/login', '/setup'])
			for (const width of [390, 1231]) {
				const { page } = await notSetUp(browser, address, { sso, width });
				await expect(page.getByRole('heading', { name: sso ? 'Choose the admin password' : 'Choose your password', level: 1 })).toBeVisible();
				await expect(page).toHaveURL(/\/setup$/);
				await expect(page.getByRole('textbox', { name: 'Password' })).toBeFocused();
				await expect(page.getByText('the way to run setup-link')).toHaveCount(0);
				await expect(page.getByRole('button', { name: 'Sign in with Pocket ID instead' })).toHaveCount(sso ? 1 : 0);
				if (address === '/') await checkA11y(page, `/setup open at ${width}`);
				await shut(page);
			}
});

test('a colleague can leave the setup page for single sign-on', async ({ browser }) => {
	const { page } = await notSetUp(browser, '/', { sso: true });
	await page.route('**/auth/generic_oidc/login', (route) => route.fulfill({ body: 'the identity provider' }));
	await page.getByRole('button', { name: 'Sign in with Pocket ID instead' }).click();
	await expect(page.getByText('the identity provider')).toBeVisible();
	await page.goto('/login?error=failed');
	await expect(page.getByRole('heading', { name: 'Choose the admin password', level: 1 })).toBeVisible();
	await expect(page.getByText('Sign-in with your identity provider failed.')).toBeVisible();
	await shut(page);
});

test('the setup page says why the password was not taken', async ({ browser }) => {
	const choose = async (claim: number, address = '/') => {
		const { page, sent } = await notSetUp(browser, address, { sso: true, claim });
		const password = page.getByRole('textbox', { name: 'Password' });
		await password.fill('a password of my own');
		await password.press('Enter');
		return { page, sent };
	};
	const second = await choose(404);
	await expect(second.page.getByRole('heading', { name: 'The password is already set' })).toBeVisible();
	await shut(second.page);

	const other = await choose(409);
	await expect(other.page.getByRole('heading', { name: 'Marmot already has an administrator' })).toBeVisible();
	await expect(other.page.getByRole('button', { name: 'Continue with Pocket ID' })).toBeVisible();
	await expect(other.page.getByText('the way to run setup-link')).toBeVisible();
	await expect(other.page.getByRole('textbox')).toHaveCount(0);
	await checkA11y(other.page, '/setup with another administrator');
	await shut(other.page);

	const late = await choose(410);
	await expect(late.page.getByText('Marmot was installed more than 30 minutes ago, so choosing the password now needs a link.')).toBeVisible();
	await expect(late.page.getByText('the way to run setup-link')).toBeVisible();
	await shut(late.page);

	// The first visitor needs no link, so an old one does not stop them.
	const old = await choose(404, '/setup#a-link-that-has-ended');
	await expect(old.page.getByRole('heading', { name: 'The password is already set' })).toBeVisible();
	expect(old.sent.map((body) => body.code)).toEqual(['a-link-that-has-ended', undefined]);
	await shut(old.page);
});

test('a password that is too short is said once', async ({ browser }) => {
	const { page, sent } = await notSetUp(browser, '/', {});
	const password = page.getByRole('textbox', { name: 'Password' });
	await expect(page.getByText(/at least 8 characters/i)).toHaveCount(1);
	await password.fill('short');
	await password.press('Enter');
	await expect(page.locator('mm-text-field').getByText('Use at least 8 characters.')).toBeVisible();
	await expect(page.locator('mm-text-field').getByText(/at least 8 characters/i)).toHaveCount(1);
	// Said once more to a screen reader, and shown nowhere else.
	await expect(page.getByRole('alert')).toHaveText('Use at least 8 characters.');
	await expect(page.locator('mm-callout')).toHaveCount(0);
	expect(sent).toEqual([]);
	await shut(page);
});

test('once the first minutes are over the setup page asks for a link', async ({ browser }) => {
	const { page } = await notSetUp(browser, '/', { setup_page: 'expired' });
	await expect(page.getByRole('heading', { name: 'Get your setup link', level: 1 })).toBeVisible();
	await expect(page.getByText('Marmot was installed more than 30 minutes ago')).toBeVisible();
	await expect(page.getByRole('textbox')).toHaveCount(0);
	await page.goto('/setup#a-link-that-has-ended');
	await page.reload();
	const password = page.getByRole('textbox', { name: 'Password' });
	await password.fill('a password of my own');
	await password.press('Enter');
	await expect(page.getByText('That link has been used or is too old.')).toBeVisible();
	await shut(page);

	const elsewhere = await notSetUp(browser, '/', { setup_page: 'address' });
	await expect(elsewhere.page.getByText("Marmot doesn't know this address as its own")).toBeVisible();
	await shut(elsewhere.page);
});

test('the sign-in form stays where it is when the setup check answers late or not at all', async ({ browser }) => {
	for (const answer of ['late', 'never', 'fails'] as const) {
		const page = await newMarmot(browser, 1231, 'Pocket ID', answer);
		const username = page.getByRole('textbox', { name: 'Username' });
		await expect(username).toBeFocused();
		const before = await username.boundingBox();
		if (answer === 'late') await expect(page.getByRole('link', { name: 'Get your setup link' })).toBeVisible();
		else await expect(page.getByText('Forgotten your password?')).toBeVisible();
		expect(await username.boundingBox(), answer).toEqual(before);
		await shut(page);
	}
});

test('too many tries to sign in are not called a wrong password', async ({ browser }) => {
	const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
	const page = await context.newPage();
	await page.route('**/api/v1/users/login', (route) => route.fulfill({ status: 429, json: { error: 'no' } }));
	await page.goto('/login');
	await page.getByRole('textbox', { name: 'Username' }).fill('admin');
	await page.getByRole('textbox', { name: 'Password' }).fill('the right password');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page.getByText('Too many tries. Wait a minute and try again.')).toBeVisible();
	await expect(page.getByText('The username or password is incorrect.')).toHaveCount(0);
	await context.close();
});

test('a long provider name stays in its button', async ({ browser }) => {
	for (const name of ['The Northern Regional Identity Portal', 'x'.repeat(80)])
		for (const width of [390, 1231]) {
			const page = await newMarmot(browser, width, name, 'now');
			const label = page.getByRole('button', { name: `Continue with ${name}` });
			await expect(label).toBeVisible();
			const inside = await label.evaluate((el) => {
				const text = el.querySelector('.label')?.getBoundingClientRect();
				const box = el.getBoundingClientRect();
				return !!text && text.left >= box.left && text.right <= box.right && text.top >= box.top && text.bottom <= box.bottom;
			});
			expect(inside, `${name} at ${width}`).toBe(true);
			expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
			await shut(page);
		}
});

test('beside Ask Marmot Home and Browse knowledge are laid out by the room that is left', async ({ page }) => {
	await page.setViewportSize({ width: 1092, height: 844 });
	// Something stale, so that Home has a second column, and no setup list, which stands in place of both
	await page.route('**/api/v1/assets/stale*', (route) =>
		route.fulfill({ json: { assets: [{ id: cat.tableID, name: cat.table, mrn: cat.tableMRN, type: 'Table' }], total: 1 } })
	);
	await page.addInitScript(() => localStorage.setItem('marmot.home.setup-hidden', '1'));
	await page.goto('/');
	const columns = page.locator('.mm-split:has(mm-panel:not([loading]))').first();
	const perRow = () => columns.evaluate((el) => getComputedStyle(el).gridTemplateColumns.split(' ').length);
	await expect.poll(perRow).toBe(2);
	await page.getByRole('button', { name: 'Ask Marmot', exact: true }).click();
	await expect.poll(perRow).toBe(1);
	// Without a single entry Browse knowledge has nothing to filter and offers the kinds to start with instead
	const entry = await call(ctx, 'POST', '/api/v1/knowledge/entries', { kind: 'guide', title: `Reading ${cat.word}`, content: 'Start with the orders.' }, 201);
	try {
		await page.goto('/knowledge/browse');
		await expect(page.locator('mm-disclosure.folded')).toBeVisible();
		await page.getByRole('button', { name: 'Ask Marmot', exact: true }).click();
		await expect(page.locator('mm-disclosure.folded')).toHaveCount(0);
		await expect(page.locator('mm-facet-sidebar')).toBeVisible();
	} finally {
		await ctx.fetch(`/api/v1/assets/${entry.asset_id}`, { method: 'DELETE' });
	}
});

test('beside Ask Marmot the filters fold by the room that is left', async ({ page }) => {
	await page.setViewportSize({ width: 1100, height: 900 });
	await page.goto(`/discover?q=${encodeURIComponent(cat.word)}`);
	const filters = page.getByRole('button', { name: 'Filters', exact: true });
	const list = page.getByRole('list', { name: 'Search results' });
	await expect(list).toBeVisible();
	await expect(filters).toHaveCount(0);
	await page.getByRole('button', { name: 'Ask Marmot', exact: true }).click();
	await expect(filters).toBeVisible();
	expect((await list.boundingBox())?.width).toBeGreaterThan(300);
});

test('beside Ask Marmot the tables of Query stay one button away, as they were left', async ({ page }) => {
	const source = { id: 'src', name: 'warehouse', plugin_id: 'postgresql', ingest_on_query: false, table_count: 2, queries_last_week: 0 };
	const table = (name: string) => ({ mrn: `mrn://asset/table/postgresql/${name}`, asset_id: name, name, type: 'Table', queries: 0 });
	await page.route('**/api/v1/query/sources**', (route) =>
		route.fulfill({
			json: new URL(route.request().url()).pathname.endsWith('/tables')
				? [table('orders'), table('customers')]
				: { sources: [source], total: 1 }
		})
	);
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.goto('/query');
	const filter = page.getByRole('searchbox', { name: 'Filter tables and columns' });
	const orders = page.getByRole('treeitem', { name: /orders/ });
	await page.getByRole('treeitem', { name: /warehouse/ }).locator('.twisty').click();
	await expect(orders).toBeVisible();
	await filter.fill('orders');

	const panel = page.getByRole('button', { name: 'Ask Marmot', exact: true });
	await panel.click();
	await expect(filter).toBeHidden();
	await page.getByRole('button', { name: 'Show or hide sources', exact: true }).click();
	await expect(filter).toHaveValue('orders');
	await expect(orders).toBeVisible();
	await panel.click();
	await expect(filter).toHaveValue('orders');
	await expect(orders).toBeVisible();

	const toolbar = page.locator('.toolbar');
	for (const [width, words] of [[390, 'Run query'], [600, 'Format SQL']] as const) {
		await page.setViewportSize({ width, height: 844 });
		await page.reload();
		// A text assertion also reads the label inside an icon button, so this reads only the words on show
		await expect.poll(() => toolbar.evaluate((el) => el.textContent)).toContain(words);
	}
});

test('a tag that cannot be taken off says so, and quick removals all stay off', async ({ page }) => {
	for (const tag of ['quick-one', 'quick-two']) await call(ctx, 'POST', `/api/v1/assets/tags/${cat.tableID}`, { tag });
	await page.goto(`/discover?q=${encodeURIComponent(cat.word)}`);
	const href = await page.getByRole('link', { name: cat.table, exact: true }).getAttribute('href');
	await page.goto(href ?? '');
	const remove = (tag: string) => page.getByRole('button', { name: `Remove ${tag}` });
	await expect(remove('quick-two')).toBeVisible();

	await page.route('**/api/v1/assets/tags/**', (route) => route.abort());
	await remove('quick-one').click();
	await expect(page.locator('mm-toast').getByText('The tags could not be saved. Try again.')).toBeVisible();
	await expect(remove('quick-one')).toBeVisible();
	await page.unroute('**/api/v1/assets/tags/**');

	// The first is answered last.
	let first = true;
	await page.route('**/api/v1/assets/tags/**', async (route) => {
		const slow = first;
		first = false;
		const response = await route.fetch();
		if (slow) await new Promise((done) => setTimeout(done, 1_500));
		await route.fulfill({ response });
	});
	await remove('quick-one').click();
	await remove('quick-two').click();
	await expect(remove('quick-two')).toHaveCount(0);
	await page.waitForTimeout(2_000);
	await expect(remove('quick-one')).toHaveCount(0);
	await expect(remove('quick-two')).toHaveCount(0);
});

test('on a phone the results come before the filters, which one button opens', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(`/discover?q=${encodeURIComponent(cat.word)}`);
	await expect(page.getByRole('list', { name: 'Search results' }).getByRole('link', { name: cat.table, exact: true })).toBeInViewport();
	const terms = page.getByRole('checkbox', { name: /^Glossary terms/ });
	await expect(terms).toBeHidden();
	await page.getByRole('button', { name: 'Filters', exact: true }).click();
	await terms.check();
	await expect(page.getByRole('list', { name: 'Search results' }).getByRole('link')).toHaveCount(1);
	await checkA11y(page, '/discover filters on a phone');
	await page.getByRole('button', { name: 'Filters (1)', exact: true }).click();
	await expect(page.getByRole('link', { name: cat.term, exact: true })).toBeInViewport();
});

test('on a phone the asset page is read first and its details stand below it', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	for (const tab of ['documentation', 'schema']) {
		await page.goto(`/discover/table/postgresql/${cat.table}?tab=${tab}`);
		// A trial click passes only when nothing lies over the element.
		await page.getByRole('heading', { level: 1, name: cat.table }).click({ trial: true });
		await page.getByRole('button', { name: 'Add tag', exact: true }).click({ trial: true });
		await page.getByRole('link', { name: 'Metadata' }).click({ trial: true });
		await expect(page.getByRole('main')).toMatchAriaSnapshot(`- region "About this asset"`);
		await page.getByText('No glossary terms are linked yet.').click({ trial: true });
		await page.getByRole('list', { name: 'Nearest lineage' }).getByRole('link', { name: cat.dashboard }).click({ trial: true });
	}
	await checkA11y(page, '/discover/[type]/[service]/[name] on a phone');
});

test('turning a phone keeps what is being typed in the asset details', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	// The details start folded beside this tab, which must not take the field away.
	await page.goto(`/discover/table/postgresql/${cat.table}?tab=schema`);
	const field = page.getByRole('searchbox', { name: 'Find a glossary term' });
	const inMain = page.getByRole('main');
	const beside = page.getByRole('complementary', { name: 'About this asset' });
	await page.getByRole('button', { name: 'Link a glossary term' }).click();
	await field.click();
	await page.keyboard.type('half a wo');

	for (const [width, place] of [[844, beside], [390, inMain]] as const) {
		await page.setViewportSize({ width, height: 1234 - width });
		await expect(place).toMatchAriaSnapshot(`- region "About this asset"`);
		await expect(field).toHaveValue('half a wo');
		await expect(field).toBeFocused();
		await expect(field).toBeInViewport();
	}
	await page.keyboard.type('rd');
	await expect(field).toHaveValue('half a word');
});

test('the lineage view draws the edge to the dashboard', async ({ page }) => {
	await page.goto(`/discover/table/postgresql/${cat.table}`);
	await page.getByRole('button', { name: 'More', exact: true }).click();
	await page.getByRole('menu', { name: 'More' }).getByRole('menuitem', { name: 'Lineage' }).click();
	await expect(page).toHaveURL(/tab=lineage/);
	const graph = page.getByRole('application', { name: `Lineage of ${cat.table}` });
	await expect(graph.getByRole('group', { name: new RegExp(`^${cat.table}, table, PostgreSQL, current asset, 0 upstream, 1 downstream`) })).toBeVisible();
	await expect(graph.getByRole('group', { name: new RegExp(`^${cat.dashboard}, dashboard, Metabase, 1 upstream, 0 downstream`) })).toBeVisible();
	await expect(graph.getByRole('group', { name: new RegExp(`^FEEDS from ${cat.table} to ${cat.dashboard}`) })).toBeAttached();
	// Observed edges start shown, so the graph opens with every edge it has.
	await expect(page.getByRole('switch', { name: 'Observed' })).toBeChecked();
	await checkA11y(page, '/discover/[type]/[service]/[name]?tab=lineage');
});

test('run history lists the run event', async ({ page }) => {
	await page.goto(`/discover/table/postgresql/${cat.table}`);
	await page.getByRole('button', { name: 'More', exact: true }).click();
	await page.getByRole('menu', { name: 'More' }).getByRole('menuitem', { name: 'Run history' }).click();
	await expect(page).toHaveURL(/tab=run-history/);
	const grid = page.getByRole('grid', { name: `Runs of ${cat.table}`, exact: true });
	await expect(grid).toMatchAriaSnapshot(`
- rowgroup:
  - row "Run Status Job Started Duration Type"
- rowgroup:
  - /children: equal
  - row:
    - gridcell
    - gridcell "Succeeded"
    - gridcell "e2e / ${cat.jobName}"
    - gridcell /Dec 1/
    - gridcell
    - gridcell "Batch"
`);
	await checkA11y(page, '/discover/[type]/[service]/[name]?tab=run-history');
});

test('the glossary finds the term and shows its definition', async ({ page }) => {
	await page.goto('/glossary');
	await page.getByRole('searchbox', { name: 'Search terms' }).fill(cat.word);
	const tree = page.getByRole('tree', { name: 'Glossary terms' });
	await expect(tree.getByRole('treeitem')).toHaveCount(1);
	await tree.getByRole('treeitem', { name: new RegExp(`^${cat.term}`) }).click();
	const article = page.getByRole('article');
	await expect(article.getByRole('heading', { level: 1, name: cat.term })).toBeVisible();
	await expect(article.getByText(`A purchase, ${cat.word}.`)).toBeVisible();
	await expect(page).toHaveURL(new RegExp(`/glossary/${cat.termID}`));
	await checkA11y(page, '/glossary/[id]');
});

test('settings lists the team and a team created in the page reaches the API', async ({ page }) => {
	await page.goto('/settings');
	await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible();
	await checkA11y(page, '/settings');
	await page.getByRole('navigation', { name: 'Settings' }).getByRole('link', { name: 'Teams' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Teams' })).toBeVisible();
	await page.getByRole('searchbox', { name: 'Search teams' }).fill(cat.word);
	const grid = page.getByRole('grid', { name: 'Teams' });
	await expect(grid.getByRole('row', { name: new RegExp(cat.team) })).toBeVisible();
	await checkA11y(page, '/settings/teams');

	const created = `${cat.word}-ui-team`;
	await page.getByRole('button', { name: 'Create team' }).click();
	// The dialog's fields are slotted into it, so they are found on the page; the second Create team button is the dialog's submit.
	const dialog = page.getByRole('dialog', { name: 'Create team' });
	await expect(dialog).toBeVisible();
	await expect(page.getByRole('textbox', { name: 'Name', exact: true })).toBeVisible();
	await checkA11y(page, '/settings/teams create team dialog');
	await page.getByRole('textbox', { name: 'Name', exact: true }).fill(created);
	await page.getByRole('button', { name: 'Create team' }).nth(1).click();
	await expect(dialog).toBeHidden();
	await expect
		.poll(async () => ((await call(ctx, 'GET', '/api/v1/teams')).teams ?? []).filter((t: { name: string }) => t.name === created).length)
		.toBe(1);
	const teams = (await call(ctx, 'GET', '/api/v1/teams')).teams as { id: string; name: string }[];
	for (const t of teams.filter((t) => t.name === created)) await ctx.fetch(`/api/v1/teams/${t.id}`, { method: 'DELETE' });

	await page.getByRole('navigation', { name: 'Settings' }).getByRole('link', { name: 'Members' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Members' })).toBeVisible();
	const user = process.env.MARMOT_ADMIN_USER || 'admin';
	await expect(page.getByRole('grid', { name: 'Members' })).toMatchAriaSnapshot(`
- rowgroup:
  - row:
    - gridcell /You/
    - gridcell
    - gridcell "${user}"
`);
	await checkA11y(page, '/settings/members');
});
