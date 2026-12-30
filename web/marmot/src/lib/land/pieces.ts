/** Work that stops in between, so that a slow machine can answer the person first. */
export type Pieces<T> = Generator<void, T, void>;

/** The longest the page waits for one piece, in milliseconds. */
const PIECE = 10;

export const pause = (): Promise<void> => new Promise((resolve) => setTimeout(resolve));

/** Does the work at once. */
export function atOnce<T>(work: Pieces<T>): T {
	let step = work.next();
	while (!step.done) step = work.next();
	return step.value;
}

/** Does the work in pieces. */
export async function inPieces<T>(work: Pieces<T>): Promise<T> {
	await pause();
	let since = performance.now();
	let step = work.next();
	while (!step.done) {
		if (performance.now() - since > PIECE) {
			await pause();
			since = performance.now();
		}
		step = work.next();
	}
	return step.value;
}
