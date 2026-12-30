import type { PageContext } from './api.ts';

/** A question offered under the box on Home, with the logo of the source it is about or an icon. */
export interface AskSuggestion {
	text: string;
	icon?: string;
	provider?: string;
	/** What is asked in place of text, where that names something. */
	ask?: string;
	/** The page the question is about, in place of Home. */
	page?: PageContext;
	/** What Marmot is told beside the question, such as the table it is about. */
	detail?: string;
	/** What picking it does in the console, such as starting a tour, in place of asking its text. */
	run?: () => void;
}

/** The questions about the person's own data to offer today: all of them while everything is new, then one, another each day. */
export function todaysQuestions<T>(questions: T[], gettingStarted: boolean, now: Date): T[] {
	if (gettingStarted || questions.length === 0) return questions;
	const day = Math.floor((now.getTime() - now.getTimezoneOffset() * 60_000) / 86_400_000);
	return [questions[day % questions.length]];
}

/** What a build of the console with pages of its own adds to Ask Marmot. */
export interface AssistantExtension {
	/** What each page shows, by route id: a kind from pageKinds in internal/core/assistant/hints.go, and the route parameter that holds the thing's id. */
	pages?: Record<string, { kind: string; id?: string }>;
	/** Icons for buttons to these pages, by path prefix. They come before the usual ones. */
	pageIcons?: [string, string][];
	/** Icons for rows of kinds the server adds, by kind. */
	itemIcons?: Record<string, string>;
	/** Questions to offer on Home in place of the usual ones. An empty answer or a failure keeps the usual ones. */
	suggestions?: (ctx: { gettingStarted: boolean }) => Promise<AskSuggestion[]>;
}

const pages = new Map<string, { kind: string; id?: string }>();
const pageIcons: [string, string][] = [];
const itemIcons = new Map<string, string>();
let suggestions: AssistantExtension['suggestions'];

/** Adds to Ask Marmot. Call it as a module loads, before the first page is drawn: nothing already on screen is drawn again. */
export function extendAssistant(ext: AssistantExtension): void {
	for (const [route, page] of Object.entries(ext.pages ?? {})) pages.set(route, page);
	pageIcons.push(...(ext.pageIcons ?? []));
	for (const [kind, icon] of Object.entries(ext.itemIcons ?? {})) itemIcons.set(kind, icon);
	suggestions = ext.suggestions ?? suggestions;
}

/** What an added page shows, or null for a page nobody added. */
export function addedPage(
	routeId: string | null,
	params: Record<string, string | undefined>
): Pick<PageContext, 'kind' | 'id'> | null {
	const page = routeId === null ? undefined : pages.get(routeId);
	return page ? { kind: page.kind, id: page.id ? params[page.id] : undefined } : null;
}

export const addedPageIcons = (): readonly [string, string][] => pageIcons;

export const addedItemIcon = (kind: string): string | undefined => itemIcons.get(kind);

export async function addedSuggestions(ctx: { gettingStarted: boolean }): Promise<AskSuggestion[]> {
	try {
		return (await suggestions?.(ctx)) ?? [];
	} catch {
		return [];
	}
}
