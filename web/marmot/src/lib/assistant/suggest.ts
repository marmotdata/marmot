import type { FirstQuestion } from '#lib/dataquery/types.ts';
import { m } from '#lib/paraglide/messages.js';
import { pageContext } from './pageContext.ts';
import { todaysQuestions, type AskSuggestion } from './registry.ts';

export const SHOWN = 3;
const LONG_NAME = 40;

/** An asset the person opened, owns or that is opened most, with its page's address and what that is made of. */
export interface AskAsset {
	name: string;
	href: string;
	route: { type: string; service: string; name: string };
	provider?: string;
}

export interface SuggestFrom {
	/** Questions about the rows of their own tables. */
	own: FirstQuestion[];
	/** The logo of the plugin with this id. */
	logoOf: (plugin: string) => string;
	assets: AskAsset[];
	failedRun?: { id: string; pipeline: string };
	gettingStarted: boolean;
	connected: boolean;
	now: Date;
}

/** Asks about an asset as if on its page. Its name is shown on the button and never sent as the person's own words, as somebody else may have chosen it. */
function about(asset: AskAsset, label: (name: string) => string, ask: string): AskSuggestion {
	const name = asset.name.length > LONG_NAME ? `${asset.name.slice(0, LONG_NAME)}…` : asset.name;
	return {
		text: label(name),
		ask,
		page: pageContext(
			'/discover/[type]/[service]/[name]',
			asset.route,
			{ pathname: asset.href, search: '', searchParams: new URLSearchParams() },
			''
		),
		...(asset.provider ? { provider: asset.provider } : { icon: 'table' })
	};
}

/** The questions under the box on Home, first about what this person has: a pipeline that failed, their own tables, then what they opened. */
export function suggest(from: SuggestFrom): AskSuggestion[] {
	const { failedRun, gettingStarted, assets } = from;
	const found: AskSuggestion[] = [];
	if (failedRun)
		found.push({
			text: m.assistant_suggest_failed_pipeline({
				name: failedRun.pipeline.replace(/[\s_-]*pipeline$/i, '') || failedRun.pipeline
			}),
			icon: 'error',
			detail: `Marmot offered this question. It is about the pipeline ${failedRun.pipeline}, whose last run failed. The id of that run is ${failedRun.id}.`
		});
	for (const q of todaysQuestions(from.own, gettingStarted, from.now))
		found.push({
			text: q.ask,
			provider: from.logoOf(q.plugin_id),
			detail: `Marmot offered this question. It is about the rows of ${q.tables.join(' and ')}, which query_data can read from the source ${q.source}.`
		});
	if (gettingStarted) {
		if (!from.connected) found.push({ text: m.assistant_suggest_warehouse(), icon: 'database' });
		found.push(
			{ text: m.assistant_suggest_agents(), icon: 'smart-toy' },
			{ text: m.assistant_suggest_capabilities(), icon: 'info' }
		);
	} else if (assets.length > 0) {
		found.push(
			about(
				assets[0],
				(name) => m.assistant_suggest_uses({ name }),
				m.assistant_suggest_uses_this()
			),
			about(
				assets[1] ?? assets[0],
				(name) => m.assistant_suggest_owner({ name }),
				m.assistant_suggest_owner_this()
			)
		);
	}
	// The usual ones make up the number, so that there is always a choice
	found.push({ text: m.assistant_suggest_attention(), icon: 'inbox' });
	if (!failedRun) found.push({ text: m.assistant_suggest_failed_pipelines(), icon: 'error' });
	found.push({ text: m.assistant_suggest_find(), icon: 'search' });
	return found.slice(0, SHOWN);
}
