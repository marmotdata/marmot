import {
	confirmPageUrl,
	POPUP_NAME,
	redeemHandoff,
	safeReturnPath,
	signedInRecently,
	STEP_UP_CHANNEL,
	STEP_UP_MESSAGE,
	StepUpError,
	type StepUpErrorCode,
	type StepUpPurpose
} from '#lib/auth/stepUpApi.ts';

let pending: { popup: Window; done: Promise<boolean> } | null = null;

/**
 * Asks the person to confirm it's them on the confirm page, in a small window over this one. Resolves true once a fresh sign-in is in place and the auth store holds its token, and false when they cancel or close the window, which is not an error to show. Rejects with a StepUpError when the confirmation went through but its session could not be taken up.
 *
 * Call it straight from a click handler, before anything is awaited, so the browser treats the window as the click's own. When the browser blocks it anyway, the confirm page opens in this tab and comes back to this page afterwards, and the promise resolves false: the action is ready again, and the person clicks once more to do it.
 */
export function confirmIdentity(purpose: StepUpPurpose): Promise<boolean> {
	if (pending && !pending.popup.closed) {
		pending.popup.focus();
		return pending.done;
	}
	// Not noopener, since the confirm page answers through window.opener
	const popup = window.open(confirmPageUrl(purpose), POPUP_NAME, 'popup,width=520,height=720');
	if (!popup) {
		const here = window.location.pathname + window.location.search + window.location.hash;
		window.location.assign(confirmPageUrl(purpose, safeReturnPath(here) ? here : '/'));
		return Promise.resolve(false);
	}

	const done = new Promise<boolean>((resolvePromise, rejectPromise) => {
		let settled = false;
		const channel =
			typeof BroadcastChannel !== 'undefined' ? new BroadcastChannel(STEP_UP_CHANNEL) : null;

		function cleanup() {
			settled = true;
			pending = null;
			window.removeEventListener('message', onMessage);
			channel?.close();
			clearInterval(closed);
		}
		function cancel() {
			if (settled) return;
			cleanup();
			resolvePromise(false);
		}
		function handle(data: unknown) {
			if (settled || typeof data !== 'object' || data === null) return;
			const msg = data as { type?: unknown; ok?: unknown; error?: unknown };
			if (msg.type !== STEP_UP_MESSAGE) return;
			cleanup();
			if (msg.ok === true) {
				redeemHandoff().then(() => resolvePromise(true), rejectPromise);
				return;
			}
			if (msg.error === 'cancelled') {
				resolvePromise(false);
				return;
			}
			const code: StepUpErrorCode =
				msg.error === 'other_user' || msg.error === 'stale' ? msg.error : 'failed';
			rejectPromise(new StepUpError(code));
		}
		// Only the window this page opened, on this origin, is listened to
		function onMessage(event: MessageEvent) {
			if (event.origin !== window.location.origin || event.source !== popup) return;
			handle(event.data);
		}

		if (channel) channel.onmessage = (event: MessageEvent) => handle(event.data);
		window.addEventListener('message', onMessage);
		// A closed window that never answered was cancelled; one whose opener was cut on the way through a provider can still answer on the channel, so allow it a moment
		const closed = setInterval(() => {
			if (!popup.closed) return;
			clearInterval(closed);
			setTimeout(cancel, 1500);
		}, 500);
	});
	pending = { popup, done };
	return done;
}

/** Resolves true when the session was signed in recently or the person has just confirmed it's them, false when they cancel. Call it straight from a click handler, like confirmIdentity. */
export function ensureRecentSignIn(purpose: StepUpPurpose): Promise<boolean> {
	return signedInRecently() ? Promise.resolve(true) : confirmIdentity(purpose);
}
