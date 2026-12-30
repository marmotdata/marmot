import { tick } from 'svelte';

type Part = HTMLElement | null | undefined;

// The room left around what is shown
const MARGIN = 24;

/** Scrolls the page, and nothing around it, until this is whole on the screen, together with what answers it if both fit. One too tall for the screen shows its heading and not its end. */
export function scrollToShow(found: HTMLElement, answers?: Part) {
	const page =
		document.querySelector('mm-app-shell')?.mainElement ?? document.scrollingElement ?? undefined;
	if (!page) return;
	const screen = page.getBoundingClientRect();
	const room = page.clientHeight - 2 * MARGIN;
	const { top, bottom } = found.getBoundingClientRect();
	const withAnswer = Math.max(bottom, answers?.getBoundingClientRect().bottom ?? bottom);
	const end = withAnswer - top <= room ? withAnswer : bottom;
	const above = top - (screen.top + MARGIN);
	const below = end - (screen.top + MARGIN + room);
	if (end - top > room || above < 0) page.scrollBy({ top: above });
	else if (below > 0) page.scrollBy({ top: below });
}

/** Brings what a test just found, or a question just asked, into view. On a small screen the button pressed is under the whole form and this is above it. To be called once, where the request ends, as the page must not move when the same words are only drawn again. */
export async function bringIntoView(find: () => Part, answers?: () => Part) {
	await tick();
	// The callouts get their height only once they have drawn themselves, and a warning is under what was found
	await new Promise((drawn) => setTimeout(drawn, 50));
	const found = find();
	if (found) scrollToShow(found, answers?.());
}
