import { writable } from 'svelte/store';
import { browser } from '$app/env';
import { fetchApi } from '#lib/api.ts';
import { auth } from '#lib/stores/auth.ts';
import { settle, takeAccess, type PersonAccess } from '#lib/iam/held.ts';

export interface UserProfile {
	id: string;
	username: string;
	name: string;
	email?: string;
	display_name?: string;
	profile_picture?: string;
	job_title?: string;
	teams?: { id: string; name: string }[];
	identities?: { provider: string }[];
	roles?: PersonAccess['roles'];
}

const CACHE_KEY = 'user-profile';
// Coming back to the tab asks again at most this often
const REFRESH_MS = 10_000;
const PATIENCE_MS = 10_000;

function readCache(): UserProfile | null {
	if (!browser) return null;
	try {
		const cached = localStorage.getItem(CACHE_KEY);
		return cached ? (JSON.parse(cached) as UserProfile) : null;
	} catch {
		return null;
	}
}

function createUserProfileStore() {
	// Seeded from the last known profile so a refresh shows the real name right
	// away instead of a placeholder while /users/me is still in flight.
	let current = readCache();
	takeAccess(current, auth.getPayload());
	const { subscribe, set } = writable<UserProfile | null>(current);
	let request: Promise<UserProfile | null> | null = null;
	let askedAt = 0;
	let asked = 0;
	let answered = 0;
	let later: ReturnType<typeof setTimeout> | undefined;

	function store(profile: UserProfile | null) {
		current = profile;
		takeAccess(profile, auth.getPayload());
		set(profile);
		if (!browser) return;
		if (profile) {
			localStorage.setItem(CACHE_KEY, JSON.stringify(profile));
		} else {
			localStorage.removeItem(CACHE_KEY);
		}
	}

	async function ask(send: () => Promise<Response>): Promise<UserProfile | null> {
		const token = auth.getToken();
		const turn = ++asked;
		askedAt = Date.now();
		try {
			const res = await send();
			if (!res.ok) return null;
			const profile = (await res.json()) as UserProfile;
			// An answer to a sign-in that has ended since says nothing about whoever is here now, and an older one nothing new
			if (token !== auth.getToken()) return null;
			if (turn > answered) {
				answered = turn;
				store(profile);
				settle();
			}
			return profile;
		} catch {
			return null;
		}
	}

	function refresh(): void {
		clearTimeout(later);
		const token = auth.getToken();
		if (!token) return;
		const wait = askedAt + REFRESH_MS - Date.now();
		if (wait > 0) {
			later = setTimeout(() => {
				if (document.visibilityState === 'visible') refresh();
			}, wait);
			return;
		}
		// Not fetchApi, which signs the person out on a refusal: nobody asked for this, so a failure changes nothing
		void ask(() =>
			fetch('/api/v1/users/me', {
				headers: { Authorization: `Bearer ${token}`, 'X-Marmot-Client': 'web' },
				signal: AbortSignal.timeout(PATIENCE_MS)
			})
		);
	}

	// A new token says what the person may do as of now, so what an earlier answer said goes; with another person or nobody signed in, all of it goes
	let signedInWith: string | null | undefined;
	auth.subscribe((token) => {
		if (!browser || token === signedInWith) return;
		const first = signedInWith === undefined;
		signedInWith = token;
		if (!first) request = null;
		if (!token || auth.getCurrentUserId() !== current?.id) store(null);
		else if (!first) store({ ...current, roles: undefined });
	});

	return {
		subscribe,
		// Every caller on a page shares one request.
		load: (): Promise<UserProfile | null> => {
			// Anonymous mode has no profile, and asking for one gets us bounced to /login.
			if (!auth.isAuthenticated()) return Promise.resolve(null);

			request ??= ask(() => fetchApi('/users/me'));
			return request;
		},
		/** Asks again who this is and what they may do now, quietly: a failed or slow answer changes nothing. */
		refresh,
		// Applies a change the caller has already saved, so the header reflects it without another request
		patch: (changes: Partial<UserProfile>) => {
			if (current) store({ ...current, ...changes });
		},
		clear: () => {
			request = null;
			store(null);
		}
	};
}

export const userProfile = createUserProfileStore();
