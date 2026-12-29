import { onMount } from 'svelte';
import { writable, derived, get } from 'svelte/store';
import { browser } from '$app/env';
import { auth } from '#lib/stores/auth.ts';
import { userProfile } from '#lib/stores/user.ts';
import { dropTaken, heldBy } from '#lib/iam/held.ts';

export interface MyAccess {
	/** Whether the caller's access has been read; until then nothing is held. */
	checked: boolean;
	/** The caller is an administrator, so every check passes. */
	admin: boolean;
	/** Permissions held over the whole catalog, through the caller's roles. */
	root: Set<string>;
	/** Permissions held anywhere, which without scoped grants is the same set as root. */
	anywhere: Set<string>;
}

const empty = (): MyAccess => ({
	checked: false,
	admin: false,
	root: new Set(),
	anywhere: new Set()
});

// Permissions come only from role assignments, which the profile lists and, until it is there, the token.
export const myAccess = writable<MyAccess>(empty());

let loadedFor: string | null = null;

/** Reads what the caller may do; pass force to read it again for the same token. */
export function loadMyAccess(force = false): Promise<MyAccess> {
	if (!browser) return Promise.resolve(empty());
	const token = auth.getToken();
	if (!token) {
		loadedFor = null;
		myAccess.set({ ...empty(), checked: true });
		return Promise.resolve(get(myAccess));
	}
	if (!force && loadedFor === token) return Promise.resolve(get(myAccess));
	loadedFor = token;
	const held = heldBy(auth.getPayload());
	const perms = new Set(held.permissions);
	const result: MyAccess = {
		checked: true,
		admin: held.roles.includes('admin'),
		root: perms,
		anywhere: new Set(perms)
	};
	// Said again only when it differs, so that pages do not load twice for an answer that changes nothing
	const before = get(myAccess);
	if (
		before.checked &&
		before.admin === result.admin &&
		before.root.size === perms.size &&
		[...perms].every((p) => before.root.has(p))
	)
		return Promise.resolve(before);
	myAccess.set(result);
	return Promise.resolve(result);
}

userProfile.subscribe(() => {
	if (loadedFor) loadMyAccess(true);
});

/** Another page opens. Until then the open one keeps what was taken away meanwhile, with whatever was typed in it. */
export function pageOpens(): void {
	dropTaken();
	if (loadedFor) loadMyAccess(true);
}

/** Runs again for a component whose data depends on what the caller may do, when that changes while it is open. */
export function onAccessChange(run: () => void): void {
	onMount(() => {
		let last = get(myAccess);
		return myAccess.subscribe((access) => {
			const changed = last.checked && access !== last;
			last = access;
			// Signing out changes it too, and then there is nothing to load
			if (changed && loadedFor) run();
		});
	});
}

/** Whether the caller holds a permission over the whole catalog. */
export function holdsAtRoot(access: MyAccess, permission: string): boolean {
	return access.admin || access.root.has(permission);
}

/** Whether the caller holds a permission anywhere, which without scoped grants equals holdsAtRoot. */
export function holdsAnywhere(access: MyAccess, permission: string): boolean {
	return holdsAtRoot(access, permission);
}

/** Reactive form of holdsAtRoot, for templates. */
export const canAtRoot = derived(
	myAccess,
	($a) => (permission: string) => holdsAtRoot($a, permission)
);
