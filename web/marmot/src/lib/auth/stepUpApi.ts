// Confirming it's you: a fresh sign-in for actions that need one, such as changing a password. It happens on the confirm page, in a small window over the page that asked or, when the browser blocks that window, in the same tab. Every way through ends with a session token minted exactly as a sign-in mints one.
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
	| 'wrong_totp'
	| 'totp_expired'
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

/** What a confirmation is for, as the confirm page says it: a kind the page knows the words for, and for some kinds the name of the thing. */
export interface StepUpPurpose {
	kind: string;
	name?: string;
}

/** The confirm page's path. */
export const CONFIRM_PATH = '/confirm';
/** The window name the confirm page opens under, so a second ask reuses it. */
export const POPUP_NAME = 'marmot-step-up';
/** The message the confirm page and /auth/step-up/done send the page that opened them. */
export const STEP_UP_MESSAGE = 'marmot:step-up';
export const STEP_UP_CHANNEL = 'marmot-step-up';
/** The sessionStorage key /auth/step-up/done reads to come back to the confirm page when a sign-in at a provider could not say where to return. */
export const STEP_UP_RETURN_KEY = 'marmot:step-up-return';

const MAX_RETURN_LENGTH = 1024;
const MAX_NAME_LENGTH = 80;

/** Whether p is a path on this origin to send the browser back to: one leading slash, no scheme, host, backslash or control character, and a page of the app rather than a server endpoint. The server holds return_to to the same rules. */
export function safeReturnPath(p: string | null | undefined): p is string {
	if (!p || p.length > MAX_RETURN_LENGTH || p[0] !== '/' || p[1] === '/' || p[1] === '\\') {
		return false;
	}
	// eslint-disable-next-line no-control-regex
	if (/[\u0000-\u001f\u007f\\]/.test(p)) return false;
	let url: URL;
	try {
		url = new URL(p, window.location.origin);
	} catch {
		return false;
	}
	if (url.origin !== window.location.origin) return false;
	let path: string;
	try {
		path = decodeURIComponent(url.pathname).toLowerCase();
	} catch {
		return false;
	}
	if (path.startsWith('//') || path.includes('\\')) return false;
	return !['/api/', '/auth/', '/oauth/', '/mcp'].some(
		(prefix) => path.startsWith(prefix) || path === prefix.replace(/\/$/, '')
	);
}

/** A name to show on the confirm page: one line of plain text, cut short. The page renders it as text, never as markup. */
export function cleanPurposeName(name: string | null | undefined): string {
	const flat = (name ?? '')
		// eslint-disable-next-line no-control-regex
		.replace(/[\u0000-\u001f\u007f-\u009f\u200b-\u200f\u2028-\u202e\u2066-\u2069]/g, ' ')
		.replace(/\s+/g, ' ')
		.trim();
	return flat.length > MAX_NAME_LENGTH ? `${flat.slice(0, MAX_NAME_LENGTH - 1).trimEnd()}…` : flat;
}

/** The confirm page's URL for purpose. With returnTo the page runs in this tab and goes back there afterwards; without it the page is a window that tells its opener. */
export function confirmPageUrl(purpose: StepUpPurpose, returnTo?: string): string {
	const params = new URLSearchParams({ for: purpose.kind });
	const name = cleanPurposeName(purpose.name);
	if (name) params.set('name', name);
	if (returnTo !== undefined) params.set('return', safeReturnPath(returnTo) ? returnTo : '/');
	return `${CONFIRM_PATH}?${params}`;
}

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

// The server counts a sign-in as recent for an hour; stopping short of that leaves time to use it
const RECENT_SIGN_IN_MS = 55 * 60 * 1000;

// Set when the server refused an action for want of a recent sign-in, until the person confirms it's them. The server's answer wins over anything this page works out from the token, so the next try asks first instead of being refused again.
let serverAskedToConfirm = false;

/** Records that the server answered reauth_required, so the next action that needs a recent sign-in confirms first. */
export function markReauthRequired(): void {
	serverAskedToConfirm = true;
}

/** Whether this session was signed in recently enough for an action that asks for a recent sign-in. The server decides; this only saves asking the person when it is plain they must, and once the server has refused it always asks. */
export function signedInRecently(): boolean {
	if (serverAskedToConfirm) return false;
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
	// A fresh sign-in is what the server asked for
	serverAskedToConfirm = false;
	// The new token replaces the old one, so the old one is revoked rather than left working until it expires. Best effort: this tab no longer uses it.
	if (previous && previous !== token) {
		fetch('/api/v1/users/sign-out', {
			method: 'POST',
			headers: { Authorization: `Bearer ${previous}`, 'X-Marmot-Client': 'web' },
			keepalive: true
		}).catch(() => {});
	}
}

async function stepUpFailure(res: Response, codes: StepUpErrorCode[]): Promise<StepUpError> {
	if (res.status === 429) return new StepUpError('rate_limited');
	const body = (await res.json().catch(() => null)) as { code?: StepUpErrorCode } | null;
	return new StepUpError(body?.code && codes.includes(body.code) ? body.code : 'failed');
}

/** Checks the password and leaves the fresh session as a login handoff, for redeemHandoff here or in the page that opened this window. When a second factor is due nothing is issued yet: it resolves the mfa token to pass to confirmWithTOTP. */
export async function confirmWithPassword(password: string): Promise<string | null> {
	const res = await fetchApi('/auth/step-up/password', {
		method: 'POST',
		body: JSON.stringify({ password, handoff: true })
	});
	if (res.status === 204) return null;
	if (res.ok) {
		const body = (await res.json().catch(() => null)) as {
			requires_totp?: boolean;
			mfa_token?: string;
		} | null;
		if (body?.requires_totp && body.mfa_token) return body.mfa_token;
		throw new StepUpError('failed');
	}
	throw await stepUpFailure(res, ['wrong_password', 'password_sign_in_off']);
}

/** Finishes a password confirmation with an authenticator or recovery code, leaving the session as a login handoff like confirmWithPassword. */
export async function confirmWithTOTP(mfaToken: string, code: string): Promise<void> {
	const res = await fetchApi('/auth/step-up/totp', {
		method: 'POST',
		body: JSON.stringify({ mfa_token: mfaToken, code, handoff: true })
	});
	if (res.status === 204) return;
	throw await stepUpFailure(res, ['wrong_totp', 'totp_expired']);
}

/** Redeems the login handoff a confirmation left and takes its session in place of this one. */
export async function redeemHandoff(): Promise<void> {
	const res = await fetchApi('/auth/exchange', { method: 'POST', prefix: '', skipAuth: true });
	if (!res.ok) throw new StepUpError('failed');
	const body = (await res.json().catch(() => null)) as { access_token?: string } | null;
	adopt(body?.access_token);
}

/** Sends this window to a single sign-on provider to sign in again. The sign-in comes back to returnTo with step_up=done, or with the reason it failed. */
export async function startSSO(provider: string, returnTo: string): Promise<void> {
	const res = await fetchApi('/auth/step-up/sso', {
		method: 'POST',
		body: JSON.stringify({ provider, return_to: returnTo })
	});
	if (res.status === 429) throw new StepUpError('rate_limited');
	if (!res.ok) throw new StepUpError('failed');
	const url = ((await res.json().catch(() => null)) as { url?: string } | null)?.url ?? '';
	if (!url.startsWith('/') || url.startsWith('//')) throw new StepUpError('failed');
	try {
		sessionStorage.setItem(STEP_UP_RETURN_KEY, returnTo);
	} catch {
		// Only needed when the provider sign-in fails before the server knows where to return.
	}
	window.location.assign(url);
}

/** Tells the page that opened this window how the confirmation went, on this origin only. */
export function tellOpener(ok: boolean, error = '') {
	const msg = { type: STEP_UP_MESSAGE, ok, error };
	try {
		window.opener?.postMessage(msg, window.location.origin);
	} catch {
		// The opener is gone or on another origin; the channel still reaches it.
	}
	try {
		const channel = new BroadcastChannel(STEP_UP_CHANNEL);
		channel.postMessage(msg);
		channel.close();
	} catch {
		// No BroadcastChannel here.
	}
}
