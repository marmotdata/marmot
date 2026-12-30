import { SvelteMap } from 'svelte/reactivity';

export interface Held {
	roles: string[];
	permissions: string[];
}

/** The part of the server's answer about a person that says what they may do. */
export interface PersonAccess {
	id: string;
	roles?: { name: string; permissions?: { resource_type: string; action: string }[] }[];
}

type Claims = { sub?: string; roles?: string[]; permissions?: string[] } | null;
type Known = Held & { id: string };

// All of this only decides what to show: the server checks every request itself.
// Kept in a map because pages follow that from a plain module too, which the unit tests of other modules load as it is.
const shared = new SvelteMap<'shown', Known | null>();
let shown: Known | null = null;
let latest: Known | null = null;
let settled = false;

function show(next: Known | null): void {
	shown = next;
	shared.set('shown', next);
}

/** From here on the open page keeps what it has: once the server has answered, or as soon as someone types before that. */
export function settle(): void {
	settled = true;
}

/** Takes what the person may do now, from the server's answer or, until there is one, their token. What is given shows at once; what is taken away stays until another page opens, so that no form closes over what someone typed. */
export function takeAccess(person: PersonAccess | null, claims: Claims): void {
	if (!claims?.sub) latest = null;
	else if (person?.roles && person.id === claims.sub)
		latest = {
			id: person.id,
			roles: person.roles.map((r) => r.name),
			permissions: person.roles.flatMap((r) =>
				(r.permissions ?? []).map((p) => `${p.resource_type}:${p.action}`)
			)
		};
	else
		latest = {
			id: claims.sub,
			roles: claims.roles ?? [],
			permissions: claims.permissions ?? []
		};
	show(
		settled && latest && shown?.id === latest.id
			? {
					id: latest.id,
					roles: [...new Set([...latest.roles, ...shown.roles])],
					permissions: [...new Set([...latest.permissions, ...shown.permissions])]
				}
			: latest
	);
}

/** Another page opens, which goes by what the person may do now. */
export function dropTaken(): void {
	if (shown !== latest) show(latest);
}

/** What the person signed in may do, as far as the open page is concerned. */
export function heldBy(claims: Claims): Held {
	const known = shared.get('shown');
	if (known && claims?.sub === known.id) return known;
	return { roles: claims?.roles ?? [], permissions: claims?.permissions ?? [] };
}
