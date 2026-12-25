import { tick } from 'svelte';

/** Brings what a test just found, or a question just asked, into view. On a small screen the button pressed is under the whole form and this is above it. To be called once, where the request ends, as the page must not move when the same words are only drawn again. */
export async function bringIntoView(find: () => HTMLElement | null | undefined) {
	await tick();
	// The callouts get their height only once they have drawn themselves, and a warning is under what was found
	await new Promise((drawn) => setTimeout(drawn, 50));
	const found = find();
	if (!found) return;
	// One too tall for the screen shows its heading and not its end
	const tall = found.offsetHeight > window.innerHeight - 120;
	found.scrollIntoView({ block: tall ? 'start' : 'nearest' });
}
