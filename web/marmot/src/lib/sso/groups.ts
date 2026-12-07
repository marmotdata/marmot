import type { SeenGroup } from './types';

/** How a mapping's group name compares with the groups seen at sign-in. Mappings match exactly, so a near match does not apply. */
export type GroupSighting =
	| { kind: 'seen'; seen: SeenGroup }
	| { kind: 'near'; seen: SeenGroup; differs: 'case' | 'spaces' }
	| { kind: 'unseen' };

/** Compares a mapped group with the groups its provider sent, the same way as the server's GroupNearMatch: only letter case and surrounding spaces count as near. */
export function groupSighting(name: string, seen: SeenGroup[]): GroupSighting {
	const exact = seen.find((g) => g.group_name === name);
	if (exact) return { kind: 'seen', seen: exact };
	const folded = name.trim().toLowerCase();
	const near = seen.find((g) => g.group_name.trim().toLowerCase() === folded);
	if (!near) return { kind: 'unseen' };
	const differs = near.group_name.trim() === name.trim() ? 'spaces' : 'case';
	return { kind: 'near', seen: near, differs };
}
