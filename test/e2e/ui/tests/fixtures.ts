import { expect, request, type APIRequestContext } from '@playwright/test';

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
