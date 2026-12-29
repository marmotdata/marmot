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

// What the server last said a person may do. Deciding what to show is all it is for: the server checks every request itself.
// Kept in a map because pages follow that from a plain module too, which the unit tests of other modules load as it is.
const known = new SvelteMap<'answer', (Held & { id: string }) | null>();

/** Takes the server's latest answer, or forgets it when there is none. */
export function takeAnswer(person: PersonAccess | null): void {
	known.set(
		'answer',
		person?.roles
			? {
					id: person.id,
					roles: person.roles.map((r) => r.name),
					permissions: person.roles.flatMap((r) =>
						(r.permissions ?? []).map((p) => `${p.resource_type}:${p.action}`)
					)
				}
			: null
	);
}

/** What the person signed in may do: the server's last answer about them, or what their token said at sign-in until there is one. */
export function heldBy(
	claims: { sub?: string; roles?: string[]; permissions?: string[] } | null
): Held {
	const answer = known.get('answer');
	if (answer && claims?.sub === answer.id) return answer;
	return { roles: claims?.roles ?? [], permissions: claims?.permissions ?? [] };
}
