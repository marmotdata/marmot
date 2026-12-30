import type { PageContext } from './api.ts';
import { addedPage } from './registry.ts';

/** What a page adds about itself, such as the SQL in its editor, set with setPageDetail. */
let detail: { path: string; text: string } | null = null;

/** Lets a page tell Marmot more about what is on it than its address says. Cleared when the page changes. */
export function setPageDetail(path: string, text: string): void {
	detail = { path, text: text.slice(0, 4000) };
}

/** The open page, from its route: what kind of thing it shows and which. title is what the page calls itself. The kinds match pageKinds in internal/core/assistant/hints.go, which says what each one's id is and what fits it. */
export function pageContext(
	routeId: string | null,
	params: Record<string, string | undefined>,
	url: Pick<URL, 'pathname' | 'search'> & { searchParams: Pick<URLSearchParams, 'get'> },
	title: string
): PageContext {
	// Only the parameters that say what the page shows: an address can also carry a sign-in code or an invite token
	const shown = ['saved', 'q', 'tab'].filter((k) => url.searchParams.get(k) !== null);
	const query = shown
		.map((k) => `${k}=${encodeURIComponent(url.searchParams.get(k) ?? '')}`)
		.join('&');
	const ctx: PageContext = {
		path: url.pathname + (query ? `?${query}` : ''),
		title: title || undefined
	};
	const added = addedPage(routeId, params);
	if (added) Object.assign(ctx, added);
	switch (added ? null : routeId) {
		case '/discover/[type]/[service]/[name]':
			// Looked up with getAssetsLookupTypeServiceName
			ctx.kind = 'asset';
			ctx.id = [params.type, params.service, params.name].map((p) => p ?? '').join('/');
			break;
		case '/glossary/[[id]]':
			if (params.id && params.id !== 'new') {
				ctx.kind = 'glossary term';
				ctx.id = params.id;
			} else ctx.kind = 'glossary';
			break;
		case '/products/[id]':
			ctx.kind = 'data product';
			ctx.id = params.id;
			break;
		case '/knowledge/[id]':
			ctx.kind = 'knowledge entry';
			ctx.id = params.id;
			break;
		case '/runs':
			ctx.kind = 'pipelines';
			break;
		case '/runs/[id]':
		case '/pipelines/[id]/edit':
			ctx.kind = 'pipeline';
			ctx.id = params.id;
			break;
		case '/agents':
		case '/agents/new':
			ctx.kind = 'agents';
			break;
		case '/agents/[id]':
		case '/agents/[id]/edit':
			ctx.kind = 'agent';
			ctx.id = params.id;
			break;
		case '/agents/[id]/runs/[runId]':
			ctx.kind = 'agent run';
			ctx.id = params.runId;
			break;
		case '/insights':
			ctx.kind = 'insights';
			break;
		case '/knowledge':
		case '/knowledge/browse':
			ctx.kind = 'knowledge';
			break;
		case '/knowledge/[id]/links':
			ctx.kind = 'knowledge entry';
			ctx.id = params.id;
			break;
		case '/knowledge/about/[id]':
			ctx.kind = 'knowledge about asset';
			ctx.id = params.id;
			break;
		case '/products':
			ctx.kind = 'data products';
			break;
		case '/query-audit':
			ctx.kind = 'query log';
			break;
		case '/notifications':
			ctx.kind = 'notifications';
			break;
		case '/settings':
		case '/account':
			ctx.kind = 'settings';
			break;
		case '/query':
			ctx.kind = 'query editor';
			ctx.id = url.searchParams.get('saved') ?? undefined;
			break;
		case '/settings/teams/[id]':
			ctx.kind = 'team';
			ctx.id = params.id;
			break;
		case '/':
			ctx.kind = 'home';
			break;
		case '/discover':
			ctx.kind = 'catalog search';
			break;
	}
	if (detail && detail.path === url.pathname) ctx.detail = detail.text;
	return ctx;
}
