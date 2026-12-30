import { fetchApi } from '#lib/api.ts';
import type { QueryCard } from '#lib/assistant/api.ts';
import type { Brand, BrandFound } from './brand.ts';
import { m } from '#lib/paraglide/messages.js';

/** A block of a page: words, or a query's result with every row the page holds. */
export interface PagePart {
	kind: 'words' | 'result';
	text?: string;
	/** When the figures the words were written for were read, when the page's are others. */
	written_for?: string;
	/** Figures in the words that the page's results no longer hold. */
	stale?: string[];
	/** Words that are not shown until they are edited, since figures they give are gone. */
	hidden?: boolean;
	result?: QueryCard;
	/** How the answer had the result shown, told to its owner once it has a unit of their own. */
	format?: QueryCard['format'] | '';
	/** The unit of each of the result's columns, empty where the catalogue states none. */
	units?: string[];
	/** The single value or the chart's total before the last refresh, when that changed it. */
	was?: Was;
	/** When the result was read, when it could not be read with the page's others. */
	read_at?: string;
	/** Why it could not, told only to the page's owner. */
	failed?: 'not_allowed' | 'source_gone' | 'source_failed';
	/** Stands in place of a result that was never read, by the columns the answer's own had. */
	missing?: { source: string; columns: string[] };
}

/** A figure as it was, and when that was read. */
export interface Was {
	value: string;
	read_at: string;
}

export interface Page {
	id: string;
	title: string;
	/** Sent back with a change, which is refused when the page has changed since. */
	version: number;
	taken_at: string;
	can_undo: boolean;
	mine: boolean;
	/** Who shares it, when it is not their own. */
	owner?: string;
	/** Whether anyone else may open it, said only to its owner. */
	shared?: boolean;
	parts: PagePart[];
	brand?: Brand;
}

export interface PageSummary {
	id: string;
	title: string;
	taken_at: string;
	last_viewed_at: string;
	archived: boolean;
	/** When an archived page is deleted unless someone opens it, once its owner was told. */
	deleted_on?: string;
	/** The message that asked the question it was made from. */
	made_from?: number;
	/** Whether anyone else may open it. */
	shared: boolean;
}

/** A page of someone else that the person may open. */
export interface SharedPage {
	id: string;
	title: string;
	owner: string;
	taken_at: string;
}

/** A person or team that may open a page. */
export interface Share {
	kind: 'user' | 'team';
	id: string;
	name: string;
	picture?: string;
	/** Whether they see the page also when they may not query its data themselves. */
	beyond: boolean;
}

/** Someone a page can be shared with. */
export interface Someone {
	kind: 'user' | 'team';
	id: string;
	name: string;
	/** Given only where two people have the same name. */
	username?: string;
}

export interface Sharing {
	shares: Share[];
	/** What Marmot found of the page's data that may be sensitive. */
	found?: string;
	/** Whether nobody sees some of the page's words, since figures they give are gone from its results. */
	words_hidden?: boolean;
	link: SharingLink;
}

/** The link that opens a page for people outside Marmot. What it holds is known only when it is made. */
export interface PageLink {
	ends_at: string;
	/** How long it was made for. */
	days: number;
	openings: number;
}

/** What stands against a page's link: its data, its text, figures read while their data was sensitive, rows picked by something sensitive, data marked as internal, or a source closed to queries. */
export interface Refusal {
	for: 'data' | 'read' | 'text' | 'filter' | 'internal' | 'source';
	why?: string;
}

export interface SharingLink {
	/** Whether an administrator allows such links. */
	allowed: boolean;
	/** Why the page can have none, or why the one it has opens nothing at present. */
	refused?: Refusal;
	current?: PageLink;
}

/** A page as someone with its link sees it. */
export interface OutsidePage {
	title: string;
	owner: string;
	taken_at: string;
	parts: PagePart[];
	brand?: Brand;
}

/** A page that someone besides its owner may open, as an administrator sees it. */
export interface OpenPage {
	id: string;
	title: string;
	owner: string;
	people: number;
	teams: number;
	link?: PageLink;
}

export interface OpenPages {
	links_allowed: boolean;
	pages: OpenPage[];
}

export interface PartEdit {
	/** The part's place on the page as it was; left out for new words. */
	part?: number;
	text?: string;
	/** The unit of a result's figure or chart, empty for none; left out to keep what it has. */
	unit?: string;
}

/** A refusal, by its code. source is the data source that could not be read. */
export class PageError extends Error {
	readonly code: string;

	constructor(code: string, source = '') {
		super(words(code, source));
		this.code = code;
	}
}

/** Why a result could not be read, and what to do about it where the page can. */
export function failedText(failed: PagePart['failed'], source: string): string {
	switch (failed) {
		case 'not_allowed':
			return m.pages_error_not_allowed({ source });
		case 'source_gone':
			return m.pages_error_source_gone({ source });
		case 'source_failed':
			return m.pages_source_failed({ source });
		default:
			return '';
	}
}

/** What Marmot found that may be sensitive, as a sentence: the server gives it as "Read parcels, tagged confidential", without who did. */
export const because = (why: string) =>
	why.replace(/^(Read|Ran|Used) /, (verb) => `Marmot ${verb.toLowerCase()}`);

/** Why a page can have no link, and what to do about it. */
export function refusalText(refusal: Refusal): string {
	const why = because(refusal.why ?? '');
	switch (refusal.for) {
		case 'text':
			return m.pages_link_refused_text({ why });
		case 'read':
			return m.pages_link_refused_read({ why });
		case 'filter':
			return m.pages_link_refused_filter({ why });
		case 'internal':
			return m.pages_link_refused_internal({ why });
		case 'source':
			return m.pages_link_refused_source();
		default:
			return m.pages_share_found({ why });
	}
}

function words(code: string, source: string): string {
	switch (code) {
		case 'no_permission':
			return m.pages_error_no_permission();
		case 'own_sign_in_required':
			return m.pages_error_own_sign_in();
		case 'no_key':
			return m.pages_no_key_body();
		case 'not_found':
			return m.pages_not_found_body();
		case 'no_data_access':
			return m.pages_error_no_data();
		case 'lost_data_access':
			return m.pages_error_lost_data();
		case 'cannot_show_data':
			return m.pages_error_cannot_show();
		case 'no_such_person':
			return m.pages_error_no_person();
		case 'too_many_shares':
			return m.pages_error_too_many_shares();
		case 'links_off':
			return m.pages_error_links_off();
		case 'no_link':
			return m.pages_link_refused();
		case 'unreadable':
			return m.pages_error_unreadable();
		case 'changed':
			return m.pages_error_changed();
		case 'invalid':
			return m.pages_error_invalid();
		case 'not_a_unit':
			return m.pages_error_unit();
		case 'not_a_logo':
			return m.pages_error_logo();
		case 'not_a_brand':
			return m.pages_error_brand();
		case 'not_an_address':
			return m.pages_error_address();
		case 'page_not_read':
			return m.pages_error_page_not_read();
		case 'busy':
			return m.pages_error_busy();
		case 'crowded':
			return m.pages_error_crowded();
		case 'nothing_to_undo':
			return m.pages_error_nothing_to_undo();
		case 'too_often':
			return m.pages_error_too_often();
		case 'too_many':
			return m.pages_error_too_many();
		case 'too_much':
			return m.pages_error_too_much();
		case 'full':
			return m.pages_error_full();
		case 'row_too_big':
			return m.pages_error_row_too_big();
		case 'no_results':
			return m.pages_error_no_results();
		case 'query_too_long':
			return m.pages_error_query_too_long();
		case 'not_allowed':
			return m.pages_error_not_allowed({ source });
		case 'source_gone':
			return m.pages_error_source_gone({ source });
		case 'source_failed':
			return m.pages_error_source_failed({ source });
		default:
			return m.pages_error_failed();
	}
}

async function call<T>(path: string, method = 'GET', body?: unknown): Promise<T> {
	return answer(
		await fetchApi(path.startsWith('/page-') ? path : `/pages${path}`, {
			method,
			body: body === undefined ? undefined : JSON.stringify(body)
		})
	);
}

async function answer<T>(res: Response): Promise<T> {
	if (res.ok) return res.status === 204 ? (undefined as T) : res.json();
	const said = await res.json().catch(() => ({}));
	if (said.code) throw new PageError(said.code, said.source);
	throw new PageError(res.status === 403 ? 'no_permission' : 'failed');
}

const at = (id: string) => `/${encodeURIComponent(id)}`;

export const listPages = () =>
	call<{ pages: PageSummary[]; shared: SharedPage[]; available: boolean }>('');
export const getPage = (id: string) => call<Page>(at(id));
/** Makes a page of the answer a message belongs to, or gives the one it has. */
export const makePage = (conversationId: string, messageId: number) =>
	call<{ id: string }>('', 'POST', { conversation_id: conversationId, message_id: messageId });
export const editPage = (page: Page, title: string, parts: PartEdit[]) =>
	call<Page>(at(page.id), 'PUT', { version: page.version, title, parts });
export const refreshPage = (page: Page) =>
	call<Page>(`${at(page.id)}/refresh`, 'POST', { version: page.version });
export const undoPage = (page: Page) =>
	call<Page>(`${at(page.id)}/undo`, 'POST', { version: page.version });
export const deletePage = (id: string) => call<void>(at(id), 'DELETE');
export const getSharing = (id: string) => call<Sharing>(`${at(id)}/sharing`);
export const findPeople = async (id: string, name: string, signal: AbortSignal) =>
	(
		await answer<{ people: Someone[] }>(
			await fetchApi(`/pages${at(id)}/people?q=${encodeURIComponent(name)}`, { signal })
		)
	).people;
export const sharePage = (id: string, kind: string, withId: string) =>
	call<Sharing>(`${at(id)}/sharing`, 'POST', { kind, id: withId });
export const unsharePage = (id: string, share: Share) =>
	call<Sharing>(`${at(id)}/sharing/${share.kind}/${encodeURIComponent(share.id)}`, 'DELETE');
/** Makes the page's link for people outside Marmot, in place of the one it has. */
export const makeLink = (id: string, days: number) =>
	call<{ token: string; sharing: Sharing }>(`${at(id)}/link`, 'POST', { days });
export const endLink = (id: string) => call<Sharing>(`${at(id)}/link`, 'DELETE');
/** Opens a page with what its link holds, whoever is signed in. */
export const openLink = async (token: string) =>
	answer<OutsidePage>(
		await fetchApi('/page-link', { skipAuth: true, headers: { 'X-Marmot-Page-Link': token } })
	);
export const openPages = () => call<OpenPages>('/page-sharing');
export const allowLinks = (allowed: boolean) =>
	call<OpenPages>('/page-sharing', 'PUT', { links_allowed: allowed });
export const closePage = (id: string) => call<OpenPages>(`/page-sharing${at(id)}`, 'DELETE');
/** How pages look, with the domain that is likely the company's. */
export type BrandSet = Brand & { website?: string };
export const getBrand = () => call<BrandSet>('/page-brand');
export const setBrand = (brand: Brand) => call<BrandSet>('/page-brand', 'PUT', brand);
/** Reads the logo, colours and font of a public web page, and changes nothing. */
export const readBrand = (address: string) =>
	call<BrandFound>('/page-brand/read', 'POST', { address });
