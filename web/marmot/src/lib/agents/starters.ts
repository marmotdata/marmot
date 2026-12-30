// Which few ready-made agents New agent shows under the composer. A pure function on plain values, so the order is the same every time and can be tested without a page.

/** What a ready-made agent is ranked by. */
export interface Starter {
	id: string;
	/** The plugins it uses, the one that starts it first. The catalogue is "catalogue". */
	uses: string[];
	/** Whether it proposes changes, rather than only reading. */
	changes: boolean;
}

/** How many ready-made agents the page shows. */
export const TOP_COUNT = 3;
/** How many of those may start from the same plugin, so one never fills the page. */
export const TOP_PER_PLUGIN = 2;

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
