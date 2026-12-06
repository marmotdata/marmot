// Confirming it's you: a fresh sign-in, made without leaving the page, for actions that need one (changing a password). Every way through ends with a session token minted exactly as a sign-in mints one.
import { fetchApi } from '#lib/api.ts';
import { auth } from '#lib/stores/auth.ts';

export interface StepUpMethod {
	type: 'password' | 'sso';
	/** The sign-in provider an sso method goes through. */
	provider?: string;
	/** The provider's display name, as configured on the server. */
	name?: string;
}

export interface StepUpMethods {
	/** The person's display name. */
	name: string;
	/** In the order to offer them. */
	methods: StepUpMethod[];
}

/** Why a confirmation did not go through. `cancelled` is the person closing the sign-in window, which is not an error to show. */
export type StepUpErrorCode =
	| 'wrong_password'
	| 'password_sign_in_off'
	| 'rate_limited'
	| 'other_user'
	| 'stale'
	| 'cancelled'
	| 'failed';

export class StepUpError extends Error {
	code: StepUpErrorCode;
	constructor(code: StepUpErrorCode) {
		super(code);
		this.name = 'StepUpError';
		this.code = code;
	}
}

/** The sessionStorage key the sign-in page reads to come back here when the sign-in ran in this tab. */
export const STEP_UP_RETURN_KEY = 'marmot:step-up-return';
const CHANNEL = 'marmot-step-up';

export async function getStepUpMethods(): Promise<StepUpMethods> {
	const res = await fetchApi('/auth/step-up/methods');
	if (!res.ok) throw new StepUpError('failed');
	const body = (await res.json()) as Partial<StepUpMethods>;
	return { name: body.name ?? '', methods: body.methods ?? [] };
}

function claimsOf(token: string): { sub?: unknown; iat?: unknown } {
	try {
		const part = token.split('.')[1] ?? '';
		return JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/')));
	} catch {
		return {};
	}
}

function subjectOf(token: string): string | null {
	const sub = claimsOf(token).sub;
	return typeof sub === 'string' ? sub : null;
}

// The server counts a sign-in as recent for five minutes; stopping short of that leaves time to use it
const RECENT_SIGN_IN_MS = 4 * 60 * 1000;

/** Whether this session was signed in recently enough for an action that asks for a recent sign-in. The server decides; this only saves asking the person when it is plain they must. */
export function signedInRecently(): boolean {
	const token = auth.getToken();
	const iat = token ? claimsOf(token).iat : undefined;
	if (typeof iat !== 'number') return false;
	const age = Date.now() - iat * 1000;
	return age >= -60_000 && age < RECENT_SIGN_IN_MS;
}

// The server binds a confirmation to the person who asked; checking again keeps a token for anyone else out of this tab whatever happens on the way.
function adopt(token: unknown) {
	if (typeof token !== 'string' || !token) throw new StepUpError('failed');
	const me = auth.getCurrentUserId();
	if (!me || subjectOf(token) !== me) throw new StepUpError('other_user');
	const previous = auth.getToken();
	auth.setToken(token);
	// The new token replaces the old one, so the old one is revoked rather than left working until it expires. Best effort: this tab no longer uses it.
	if (previous && previous !== token) {
		fetch('/api/v1/users/sign-out', {
			method: 'POST',
			headers: { Authorization: `Bearer ${previous}`, 'X-Marmot-Client': 'web' },
			keepalive: true
		}).catch(() => {});
	}
}

export async function confirmWithPassword(password: string): Promise<void> {
	const res = await fetchApi('/auth/step-up/password', {
		method: 'POST',
		body: JSON.stringify({ password })
	});
	const body = (await res.json().catch(() => null)) as {
		access_token?: string;
		code?: string;
	} | null;
	if (res.status === 429) throw new StepUpError('rate_limited');
	if (!res.ok) {
		if (body?.code === 'wrong_password' || body?.code === 'password_sign_in_off') {
			throw new StepUpError(body.code);
		}
		throw new StepUpError('failed');
	}
	adopt(body?.access_token);
}

async function redeemHandoff(): Promise<void> {
	const res = await fetchApi('/auth/exchange', { method: 'POST', prefix: '', skipAuth: true });
	if (!res.ok) throw new StepUpError('failed');
	const body = (await res.json().catch(() => null)) as { access_token?: string } | null;
	adopt(body?.access_token);
}

/**
 * Signs in again at a single sign-on provider in a popup, and adopts the fresh session it ends with. When the browser blocks the popup, the sign-in runs in this tab instead and comes back to this page signed in, so the promise never settles.
 *
 * Call it straight from a click handler: the popup opens before anything is awaited, so the browser treats it as the click's own window.
 */
export function confirmWithSSO(provider: string): Promise<void> {
	// Not noopener, since the sign-in page answers through window.opener
	const popup = window.open('', 'marmot-step-up', 'popup,width=520,height=720');

	return new Promise<void>((resolvePromise, rejectPromise) => {
		let done = false;
		const channel =
			popup && typeof BroadcastChannel !== 'undefined' ? new BroadcastChannel(CHANNEL) : null;
		let closed: ReturnType<typeof setInterval> | undefined;

		function cleanup() {
			done = true;
			window.removeEventListener('message', onMessage);
			channel?.close();
			clearInterval(closed);
		}
		function fail(code: StepUpErrorCode) {
			if (done) return;
			cleanup();
			try {
				popup?.close();
			} catch {
				// Already gone.
			}
			rejectPromise(new StepUpError(code));
		}
		function handle(data: unknown) {
			if (done || typeof data !== 'object' || data === null) return;
			const msg = data as { type?: unknown; ok?: unknown; error?: unknown };
			if (msg.type !== 'marmot:step-up') return;
			cleanup();
			if (msg.ok !== true) {
				const code = msg.error === 'other_user' || msg.error === 'stale' ? msg.error : 'failed';
				rejectPromise(new StepUpError(code));
				return;
			}
			redeemHandoff().then(resolvePromise, rejectPromise);
		}
		function onMessage(event: MessageEvent) {
			if (event.origin !== window.location.origin || event.source !== popup) return;
			handle(event.data);
		}

		(async () => {
			let url: string;
			try {
				const res = await fetchApi('/auth/step-up/sso', {
					method: 'POST',
					body: JSON.stringify({ provider })
				});
				if (res.status === 429) return fail('rate_limited');
				if (!res.ok) return fail('failed');
				url = ((await res.json()) as { url?: string }).url ?? '';
			} catch {
				return fail('failed');
			}
			if (!url.startsWith('/') || url.startsWith('//')) return fail('failed');

			if (!popup) {
				try {
					sessionStorage.setItem(
						STEP_UP_RETURN_KEY,
						window.location.pathname + window.location.search + window.location.hash
					);
				} catch {
					// Without sessionStorage the sign-in page cannot come back here; it still signs in.
				}
				window.location.assign(url);
				return;
			}

			if (channel) channel.onmessage = (event: MessageEvent) => handle(event.data);
			window.addEventListener('message', onMessage);
			popup.location.href = url;
			// A closed popup that never answered ends the wait; one that cut the opener can still answer on the channel, so allow it a moment
			closed = setInterval(() => {
				if (!popup.closed) return;
				clearInterval(closed);
				setTimeout(() => fail('cancelled'), 1500);
			}, 500);
		})();
	});
}
