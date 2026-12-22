import type { AgentStateFilter } from './api';

// The /agents page keeps its search, filters and page in the query string, so a link opens the same list and Back undoes a change. Defaults are left out of the URL.

/** Whose agents the list shows: the viewer's own, or every agent they may see. */
export type AgentsScope = 'mine' | 'all';

/** Which agents the list shows: those that run in Marmot, those that run elsewhere and report to it, or both. */
export type AgentsKind = 'marmot' | 'observed';

export interface AgentsListQuery {
	/** Words to find agents by, within the scope. */
	search: string;
	scope: AgentsScope;
	/** Empty is both kinds. */
	kind: AgentsKind | '';
	/** Empty is any state. */
	state: AgentStateFilter | '';
	page: number;
}

const STATES: AgentStateFilter[] = ['attention', 'running', 'paused'];
const KINDS: AgentsKind[] = ['marmot', 'observed'];

export function parseAgentsQuery(params: Pick<URLSearchParams, 'get'>): AgentsListQuery {
	const page = Number.parseInt(params.get('page') ?? '', 10);
	const state = params.get('state') ?? '';
	return {
		search: params.get('q') ?? '',
		scope: params.get('scope') === 'mine' ? 'mine' : 'all',
		kind: KINDS.find((k) => k === params.get('kind')) ?? '',
		state: STATES.find((s) => s === state) ?? '',
		page: Number.isFinite(page) && page > 1 ? page : 1
	};
}

/** The query string for a list state, without the leading "?". */
export function agentsQueryString(query: AgentsListQuery): string {
	const params = new URLSearchParams();
	if (query.search.trim()) params.set('q', query.search.trim());
	if (query.scope === 'mine') params.set('scope', 'mine');
	if (query.kind) params.set('kind', query.kind);
	if (query.state) params.set('state', query.state);
	if (query.page > 1) params.set('page', String(query.page));
	return params.toString();
}

/** Whether a search, a kind or a state narrows the list. */
export function isFiltered(query: AgentsListQuery): boolean {
	return !!query.search.trim() || !!query.kind || !!query.state;
}

/** Whether agents that run elsewhere belong in the list: they are nobody's own and have no state Marmot knows. */
export function showsObserved(query: AgentsListQuery): boolean {
	return query.kind !== 'marmot' && query.scope === 'all' && !query.state;
}
