import type { Action } from './api.ts';

/** What the open page shows beyond what its address says, such as the id of the asset it looked up by name. */
let shown: { path: string; ids: string[] } | null = null;

/** Lets a page say which things it shows, by id or MRN. It counts until another page is open. */
export function setPageShows(path: string, ids: string[]): void {
	shown = { path, ids };
}

/** Where the things of an API's collection are listed, where that is not at a page of the same name. */
const LISTED: Record<string, string> = { assets: '/discover', teams: '/settings/teams' };
/** Pages for one thing that list all of its kind beside it. */
const WITH_LIST = ['/glossary/[[id]]'];
/** Pages with documentation on them, whose changes name the page of it and not what it is about. */
const WITH_DOCS = ['/discover/[type]/[service]/[name]', '/products/[id]'];

/** Whether the open page shows what a change was made to, so that it is out of date now. */
export function onPage(
	action: Pick<Action, 'path' | 'body'>,
	page: {
		route: { id: string | null };
		params: Record<string, string | undefined>;
		url: Pick<URL, 'pathname'> & { searchParams: Pick<URLSearchParams, 'get'> };
	}
): boolean {
	const route = page.route.id ?? '';
	const path = action.path.split('?')[0];
	const [collection, ...rest] = path.replace(/^\/api\/v1\//, '').split('/');
	const named = [...rest.map(decode), ...textsIn(action.body)];
	const ids = [page.params.id, page.url.searchParams.get('saved')];
	if (shown?.path === page.url.pathname) ids.push(...shown.ids);
	if (ids.some((id) => id && named.includes(id))) return true;
	if (collection === 'docs' && rest[0] === 'pages') return WITH_DOCS.includes(route);
	if (route.includes('[') && !WITH_LIST.includes(route)) return false;
	const list = LISTED[collection] ?? `/${collection}`;
	return route === list || route.startsWith(`${list}/`);
}

function decode(part: string): string {
	try {
		return decodeURIComponent(part);
	} catch {
		return part;
	}
}

function textsIn(value: unknown): string[] {
	if (typeof value === 'string') return [value];
	return value && typeof value === 'object' ? Object.values(value).flatMap(textsIn) : [];
}
