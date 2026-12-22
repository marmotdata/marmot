import { writable } from 'svelte/store';
import { auth } from '#lib/stores/auth.ts';
import { listChanges } from './api.ts';

// Asked again at most this often as someone moves around, and at once after they decide something
const TTL_MS = 60_000;

/** How many changes wait for the person signed in, for the navigation. 0 until asked and for anyone who may not use tools. */
export const waitingChanges = writable(0);

let askedAt = 0;
let askedFor: string | null = null;

export async function refreshWaitingChanges(force = false): Promise<void> {
	const who = auth.getCurrentUserId();
	if (!who || !auth.hasPermission('tool', 'use')) {
		waitingChanges.set(0);
		return;
	}
	if (!force && who === askedFor && Date.now() - askedAt < TTL_MS) return;
	askedFor = who;
	askedAt = Date.now();
	try {
		const { total } = await listChanges({ waiting: true, limit: 1 });
		waitingChanges.set(total);
	} catch {
		// The count is a hint, so a failed look keeps the last one
	}
}
