import { m } from '#lib/paraglide/messages.js';
import { mrnShortName } from '#lib/mrn.ts';
import { formatNumber } from '#lib/utils/format.ts';

// Asset types whose plural English cannot be made by adding an s; the rest fall back to the generic count.
const CONTAINED_NAMES: Record<string, (p: { count: number; formatted: string }) => string> = {
	branch: m.lineage_contained_branches,
	issue: m.lineage_contained_issues,
	'pull request': m.lineage_contained_pull_requests
};

/** Names a count of contained assets of one type, e.g. "312 branches". */
export function containedName(count: number, type: string): string {
	const named = CONTAINED_NAMES[type.toLowerCase().replace(/[_-]/g, ' ')];
	return named
		? named({ count, formatted: formatNumber(count) })
		: m.lineage_cluster_asset_count({ count, type: type.toLowerCase() });
}

/** A partition's name without its database and schema, which are its table's. */
export function partitionName(mrn: string): string {
	return mrnShortName(mrn).split('.').pop() ?? mrn;
}
