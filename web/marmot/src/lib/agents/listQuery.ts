import type { AgentStateFilter } from './api.ts';

// The /agents page keeps its search, filters and page in the query string, so a link opens the same list and Back undoes a change. Defaults are left out of the URL.

/** Whose agents the list shows: the viewer's own, or every agent they may see. */
export type AgentsScope = 'mine' | 'all';

export interface AgentsListQuery {
	/** Words to find agents by, within the scope. */
	search: string;
	scope: AgentsScope;
	/** Empty is any state. */
	state: AgentStateFilter | '';
	/** Only agents that name this model connection; empty is any. */
	model: string;
	page: number;
}

const STATES: AgentStateFilter[] = ['attention', 'running', 'paused'];

export function parseAgentsQuery(params: Pick<URLSearchParams, 'get'>): AgentsListQuery {
	const page = Number.parseInt(params.get('page') ?? '', 10);
	const state = params.get('state') ?? '';
	return {
		search: params.get('q') ?? '',
		scope: params.get('scope') === 'mine' ? 'mine' : 'all',
		state: STATES.find((s) => s === state) ?? '',
		model: params.get('model') ?? '',
		page: Number.isFinite(page) && page > 1 ? page : 1
	};
}

/** The query string for a list state, without the leading "?". */
export function agentsQueryString(query: AgentsListQuery): string {
	const params = new URLSearchParams();
	if (query.search.trim()) params.set('q', query.search.trim());
	if (query.scope === 'mine') params.set('scope', 'mine');
	if (query.state) params.set('state', query.state);
	if (query.model) params.set('model', query.model);
	if (query.page > 1) params.set('page', String(query.page));
	return params.toString();
}

/** Whether a search, a state or a model narrows the list. */
export function isFiltered(query: AgentsListQuery): boolean {
	return !!query.search.trim() || !!query.state || !!query.model;
}

/** Whether agents that run elsewhere belong in the list: they are nobody's own and have no state or model Marmot knows. */
export function showsObserved(query: AgentsListQuery): boolean {
	return query.scope === 'all' && !query.state && !query.model;
}
