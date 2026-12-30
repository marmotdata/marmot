import { MediaQuery } from 'svelte/reactivity';

/** What the open Ask Marmot panel leaves the page, in pixels without its gutters, and 0 while the panel is shut. The app's layout measures it. */
export const beside = $state({ page: 0, withBlade: 0 });

/** Whether the page has at most this much room beside the open Ask Marmot panel. It is false while the panel is shut. */
export function squeezed(pixels: number): boolean {
	return beside.page > 0 && beside.page <= pixels;
}

/** Room is a media query for a page's own room: true in a window of at most `pixels`, and where the open Ask Marmot panel leaves the page at most `besidePanel`. In CSS a page asks with `@container` in place of `@media`, which the layout answers in the same way. */
export class Room {
	#window: MediaQuery;
	#besidePanel: number;

	constructor(pixels: number, besidePanel = pixels) {
		this.#window = new MediaQuery(`max-width: ${pixels}px`, false);
		this.#besidePanel = besidePanel;
	}

	get current(): boolean {
		return this.#window.current || squeezed(this.#besidePanel);
	}
}
