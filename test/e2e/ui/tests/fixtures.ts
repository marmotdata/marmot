import { expect, request, test, type APIRequestContext, type Page } from '@playwright/test';

// Everything a journey reads it creates first through the REST API, under a word no other object contains, so the journeys never depend on seed data.
export function uniq(prefix: string): string {
	return prefix + Date.now().toString(36) + Math.floor(Math.random() * 1e6).toString(36);
}

export async function api(): Promise<APIRequestContext> {
	return request.newContext({
		baseURL: process.env.MARMOT_URL,
		extraHTTPHeaders: { 'X-API-Key': process.env.MARMOT_API_KEY ?? '' }
	});
}

export async function call<T = any>(ctx: APIRequestContext, method: string, path: string, data?: unknown, status = 200): Promise<T> {
	const res = await ctx.fetch(path, { method, data });
	expect(res.status(), `${method} ${path}: ${await res.text()}`).toBe(status);
	const text = await res.text();
	return (text ? JSON.parse(text) : undefined) as T;
}

export interface Catalog {
	word: string;
	table: string;
	tableMRN: string;
	tableID: string;
	dashboard: string;
	term: string;
	termID: string;
	team: string;
	teamID: string;
	jobName: string;
	cleanup: () => Promise<void>;
}

// seed writes two assets joined by an edge, a run with one run-history event on the table, a user summary and tag on the table, a glossary term and a team.
export async function seed(ctx: APIRequestContext): Promise<Catalog> {
	const word = uniq('uiqx');
	const table = `${word}_orders`;
	const dashboard = `${word}_revenue`;
	const tableMRN = `mrn://asset/table/postgresql/${table}`;
	const dashMRN = `mrn://asset/dashboard/metabase/${dashboard}`;
	const pipeline = `${word}-pipeline`;
	const jobName = `${word}_load`;
	const run = await call(ctx, 'POST', '/api/v1/runs/start', { pipeline_name: pipeline, source_name: 'e2e', config: {} });
	await call(ctx, 'POST', '/api/v1/runs/assets/batch', {
		pipeline_name: pipeline,
		source_name: 'e2e',
		run_id: run.run_id,
		assets: [
			{ name: table, mrn: tableMRN, type: 'Table', providers: ['PostgreSQL'] },
			{ name: dashboard, mrn: dashMRN, type: 'Dashboard', providers: ['Metabase'] }
		],
		lineage: [{ source: tableMRN, target: dashMRN, type: 'DIRECT' }],
		run_history: [
			{ asset_mrn: tableMRN, run_id: `${word}-run`, job_namespace: 'e2e', job_name: jobName, event_type: 'COMPLETE', event_time: '2026-12-01T09:30:00Z' }
		]
	});
	await call(ctx, 'POST', '/api/v1/runs/complete', { run_id: run.run_id, status: 'completed' });
	const tableID = (await call(ctx, 'GET', `/api/v1/mrn/resolve?mrn=${encodeURIComponent(tableMRN)}`)).id;
	const dashID = (await call(ctx, 'GET', `/api/v1/mrn/resolve?mrn=${encodeURIComponent(dashMRN)}`)).id;
	await call(ctx, 'PUT', `/api/v1/assets/${tableID}`, { user_description: `Every order placed, ${word}.`, tags: [`${word}-gold`] });
	const term = `${word} order`;
	const termID = (await call(ctx, 'POST', '/api/v1/glossary/', { name: term, definition: `A purchase, ${word}.` }, 201)).id;
	const team = `${word}-team`;
	const teamID = (await call(ctx, 'POST', '/api/v1/teams', { name: team, description: `Owns ${word}` }, 201)).id;
	return {
		word,
		table,
		tableMRN,
		tableID,
		dashboard,
		term,
		termID,
		team,
		teamID,
		jobName,
		cleanup: async () => {
			for (const p of [`/api/v1/assets/${tableID}`, `/api/v1/assets/${dashID}`, `/api/v1/glossary/${termID}`, `/api/v1/teams/${teamID}`]) {
				await ctx.fetch(p, { method: 'DELETE' });
			}
		}
	};
}

// pageText is everything a person can read or hear on the page: text nodes inside open shadow roots as well as the light DOM, plus the aria-label, title, placeholder and alt attributes, since design-system elements draw much of the page in shadow DOM that innerText leaves out.
export async function pageText(page: Page): Promise<string> {
	return page.evaluate(() => {
		const out: string[] = [];
		const walk = (n: Node) => {
			if (n.nodeType === Node.TEXT_NODE) {
				out.push(n.textContent ?? '');
				return;
			}
			if (n instanceof Element) {
				if (n.tagName === 'SCRIPT' || n.tagName === 'STYLE') return;
				for (const a of ['aria-label', 'title', 'placeholder', 'alt']) {
					const v = n.getAttribute(a);
					if (v) out.push(v);
				}
				if (n.shadowRoot) walk(n.shadowRoot);
			}
			n.childNodes.forEach(walk);
		};
		walk(document.body);
		return out.join(' ').replace(/\s+/g, ' ');
	});
}

// permissionIds lists every permission the server knows, in both spellings people could leak into the UI: the server's names (manage_assets) and resource:action (assets:manage).
export async function permissionIds(ctx: APIRequestContext): Promise<string[]> {
	const roles = await call<{ permissions?: { name: string; resource_type: string; action: string }[] }[] | { roles: { permissions?: { name: string; resource_type: string; action: string }[] }[] }>(ctx, 'GET', '/api/v1/roles');
	const list = Array.isArray(roles) ? roles : roles.roles;
	const ids = new Set<string>();
	for (const r of list) for (const p of r.permissions ?? []) ids.add(p.name).add(`${p.resource_type}:${p.action}`);
	return [...ids].sort();
}

export interface Viewer {
	id: string;
	username: string;
	// The password the admin chose, which the first sign-in has to replace with ownPassword
	password: string;
	ownPassword: string;
	cleanup: () => Promise<void>;
}

// createViewer makes a user holding only the lowest built-in role, user, which can read the catalog but manage nothing.
export async function createViewer(ctx: APIRequestContext): Promise<Viewer> {
	const username = uniq('viewer');
	const password = `${uniq('Pw-')}-${uniq('x')}!`;
	const user = await call(ctx, 'POST', '/api/v1/users', { name: `Viewer ${username}`, username, password, role_names: ['user'] });
	expect(user.roles.map((r: { name: string }) => r.name)).toEqual(['user']);
	return { id: user.id, username, password, ownPassword: `${password}-own`, cleanup: async () => void (await ctx.fetch(`/api/v1/users/${user.id}`, { method: 'DELETE' })) };
}

// Presses Sign in, and once more after the wait the server asks for: it takes ten tries a minute from one address, and the journeys all come from one.
export async function pressSignIn(page: Page): Promise<void> {
	const press = async () => {
		const answer = page.waitForResponse((r) => r.url().endsWith('/api/v1/users/login'));
		await page.getByRole('button', { name: 'Sign in' }).click();
		return answer;
	};
	const answer = await press();
	if (answer.status() !== 429) return;
	const wait = (Number(answer.headers()['retry-after']) + 1) * 1000;
	test.setTimeout(test.info().timeout + wait);
	await new Promise((done) => setTimeout(done, wait));
	expect((await press()).status(), 'the server takes a try again after the wait it asked for').not.toBe(429);
}

// signIn signs in through the login page; with newPassword it expects the first sign-in of an account an admin created, which must choose its own password before it goes on, and chooses newPassword as that person would.
export async function signIn(page: Page, username: string, password: string, newPassword?: string): Promise<void> {
	await page.goto('/login');
	await page.getByRole('textbox', { name: 'Username' }).fill(username);
	await page.getByRole('textbox', { name: 'Password' }).fill(password);
	await pressSignIn(page);
	if (newPassword !== undefined) {
		await expect(page.getByRole('heading', { level: 1, name: 'Choose a new password' })).toBeVisible();
		await page.getByRole('textbox', { name: 'New password', exact: true }).fill(newPassword);
		await page.getByRole('textbox', { name: 'Confirm new password', exact: true }).fill(newPassword);
		await page.getByRole('button', { name: 'Change password' }).click();
	}
	await expect(page.getByRole('button', { name: /^Account menu for / })).toBeVisible();
}

// Raw permission ids in either spelling, for pages that must never show one: resource:action such as assets:manage, and the server's names such as manage_assets.
export const permissionPattern = /\b[a-z][a-z_]*:(view|manage|emit|serve|query)\b|\b(view|manage|emit|serve|query)_[a-z_]+\b/g;
