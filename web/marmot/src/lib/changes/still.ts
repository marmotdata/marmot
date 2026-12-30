// Longer than the pause between the clicks of a double click, and shorter than it takes to read what a press would do
const SETTLE_MS = 700;

/** Says whether what lies under the pointer has stayed there long enough to be meant. A press right after something moved or took another's place was aimed at what was there before. */
export function stillness(now: () => number = () => performance.now()) {
	let at = now();
	return {
		moved: () => void (at = now()),
		still: () => now() - at >= SETTLE_MS
	};
}
