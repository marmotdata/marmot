// How the ready-made agents are picked and found: which few New agent shows under the composer, and how the list that opens from it is searched, filtered and grouped. Pure functions on plain values, so the order is the same every time and can be tested without a page.

/** The groups of ready-made agents, in the order the list shows them. */
export const STARTER_GROUPS = [
	'alerts',
	'pods_and_releases',
	'pull_requests',
	'runs_and_tables',
	'schedules'
] as const;

export type StarterGroup = (typeof STARTER_GROUPS)[number];

/** What a ready-made agent is ranked and found by. */
export interface Starter {
	id: string;
	group: StarterGroup;
	/** The plugins it uses, the one that starts it first. The catalogue is "catalogue". */
	uses: string[];
	/** Whether it proposes changes, rather than only reading. */
	changes: boolean;
	/** The action alone, which the list shows. */
	short: string;
}

/** How many ready-made agents the page shows before the list. */
export const TOP_COUNT = 3;
/** How many of those may start from the same plugin, so one never fills the page. */
export const TOP_PER_PLUGIN = 2;
/** How many of a group the list shows before "Show all". */
export const GROUP_PREVIEW = 4;
/** How many the list shows to a page once it is one group. */
export const LIST_PAGE_SIZE = 10;

/** The few to show on the page: those that combine most plugins first, then those that act before those that only read, at most two to a plugin that starts them. Ties keep the catalogue's own order, so the same instance always sees the same few. The caller passes only agents whose needs are met. */
export function topStarters<T extends Starter>(
	items: T[],
	count = TOP_COUNT,
	perPlugin = TOP_PER_PLUGIN
): T[] {
	const ranked = items
		.map((item, index) => ({ item, index }))
		.sort(
			(a, b) =>
				new Set(b.item.uses).size - new Set(a.item.uses).size ||
				Number(b.item.changes) - Number(a.item.changes) ||
				a.index - b.index
		);
	const taken = new Map<string, number>();
	const out: T[] = [];
	for (const { item } of ranked) {
		if (out.length >= count) break;
		const main = item.uses[0] ?? '';
		if ((taken.get(main) ?? 0) >= perPlugin) continue;
		taken.set(main, (taken.get(main) ?? 0) + 1);
		out.push(item);
	}
	return out;
}

export interface StarterFilter {
	term: string;
	/** A plugin id, or empty for any. */
	plugin: string;
}

/** The agents that match a search and a plugin. The search looks in the short line and in `words`, which is where the caller puts the group and plugin names as people read them. */
export function filterStarters<T extends Starter>(
	items: T[],
	filter: StarterFilter,
	words: (item: T) => string
): T[] {
	const term = filter.term.trim().toLowerCase();
	return items.filter(
		(item) =>
			(!filter.plugin || item.uses.includes(filter.plugin)) &&
			(!term || `${item.short} ${words(item)}`.toLowerCase().includes(term))
	);
}

/** How many agents each non-empty group has, in the list's order. */
export function groupCounts(items: Starter[]): { group: StarterGroup; count: number }[] {
	return STARTER_GROUPS.map((group) => ({
		group,
		count: items.filter((i) => i.group === group).length
	})).filter((g) => g.count > 0);
}

/** Every plugin the agents use, each once, in the order they first appear. */
export function pluginsUsed(items: Starter[]): string[] {
	return [...new Set(items.flatMap((i) => i.uses))];
}

/** One page of a group, with the 1-based page kept inside what exists. */
export function pageOf<T>(
	items: T[],
	page: number,
	size = LIST_PAGE_SIZE
): { rows: T[]; page: number } {
	const last = Math.max(1, Math.ceil(items.length / size));
	const at = Math.min(Math.max(1, page), last);
	return { rows: items.slice((at - 1) * size, at * size), page: at };
}
