import { edgeKind } from '#components/lineage/graph.ts';
import { typeInPlural } from '#components/runs/missing.ts';
import type { LineageResponse } from '#lib/lineage/types.ts';
import { m } from '#lib/paraglide/messages.js';

/** What becomes of what is in the asset `mrn` when it alone is deleted, or nothing when it holds nothing. */
export function whatStays(lineage: LineageResponse | null, mrn: string): string {
	const nodes = new Map(lineage?.nodes.map((n) => [n.id, n]));
	// The partitions of a table come as a count, not as nodes of their own.
	const partitions = nodes.get(mrn)?.partitions ?? 0;
	if (partitions > 0) return m.asset_delete_contents({ count: partitions, types: 'partitions' });
	const held = new Set(
		(lineage?.edges ?? [])
			.filter((e) => e.source === mrn && edgeKind(e.type) === 'CONTAINS')
			.map((e) => e.target)
	);
	if (held.size === 0) return '';
	const types = new Set([...held].map((id) => nodes.get(id)?.asset?.type ?? ''));
	const [type] = types;
	return m.asset_delete_contents({
		count: held.size,
		types: typeInPlural(types.size === 1 && type ? type : 'Asset')
	});
}
