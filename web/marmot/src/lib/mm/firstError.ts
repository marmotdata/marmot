import { tick } from 'svelte';

/** Brings the first field that shows an error into view and puts the cursor in it, once what holds it is open. */
export async function focusFirstError(within: Element | null | undefined) {
	await tick();
	// A fold lays its content out a frame after it opens
	await new Promise(requestAnimationFrame);
	// Every form element of the design system says what is wrong with it in error
	const wrong = [...(within?.querySelectorAll<HTMLElement & { error?: unknown }>('*') ?? [])].find(
		(f) => typeof f.error === 'string' && f.error
	);
	wrong?.scrollIntoView({ block: 'center' });
	wrong?.focus({ preventScroll: true });
}
