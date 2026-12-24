import { fetchApi } from '#lib/api.ts';
import type { QueryCard } from '#lib/assistant/api.ts';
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
	/** The unit of each of the result's columns, empty where the catalogue states none. */
	units?: string[];
	/** The single value or the chart's total before the last refresh, when that changed it. */
	was?: Was;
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
	parts: PagePart[];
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
}

export interface PartEdit {
	/** The part's place on the page as it was; left out for new words. */
	part?: number;
	text?: string;
}

/** A refusal, by its code. source is the data source that could not be read. */
export class PageError extends Error {
	readonly code: string;

	constructor(code: string, source = '') {
		super(words(code, source));
		this.code = code;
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
		case 'unreadable':
			return m.pages_error_unreadable();
		case 'changed':
			return m.pages_error_changed();
		case 'invalid':
			return m.pages_error_invalid();
		case 'busy':
			return m.pages_error_busy();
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
	const res = await fetchApi(`/pages${path}`, {
		method,
		body: body === undefined ? undefined : JSON.stringify(body)
	});
	if (res.ok) return res.status === 204 ? (undefined as T) : res.json();
	const said = await res.json().catch(() => ({}));
	if (said.code) throw new PageError(said.code, said.source);
	throw new PageError(res.status === 403 ? 'no_permission' : 'failed');
}

const at = (id: string) => `/${encodeURIComponent(id)}`;

export const listPages = () => call<{ pages: PageSummary[]; available: boolean }>('');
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
