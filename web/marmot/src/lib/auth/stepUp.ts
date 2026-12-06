import { mount, unmount } from 'svelte';
import ConfirmIdentityDialog from '#components/auth/ConfirmIdentityDialog.svelte';
import { signedInRecently } from '#lib/auth/stepUpApi.ts';

let pending: Promise<boolean> | null = null;

/**
 * Asks the person to confirm it's them, in a dialog over the current page. Resolves true once a fresh sign-in is in place and the auth store holds its token, false when they cancel. Call it when an action answers `reauth_required`, then retry the action on true.
 *
 * When a single sign-on popup is blocked, the sign-in runs in this tab and returns to this page signed in, so the promise does not settle; the person repeats the action.
 */
export function confirmIdentity(): Promise<boolean> {
	if (pending) return pending;
	pending = new Promise<boolean>((resolvePromise) => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const dialog = mount(ConfirmIdentityDialog, {
			target,
			props: {
				onDone(confirmed: boolean) {
					pending = null;
					resolvePromise(confirmed);
					// Let the dialog finish closing and hand focus back before it goes
					setTimeout(() => {
						void unmount(dialog);
						target.remove();
					}, 400);
				}
			}
		});
	});
	return pending;
}

/** Resolves true when the session was signed in recently or the person has just confirmed it's them, false when they cancel. */
export async function ensureRecentSignIn(): Promise<boolean> {
	return signedInRecently() || confirmIdentity();
}
