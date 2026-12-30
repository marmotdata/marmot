const SKIPPED_KEY = 'marmot.home.skipped';

function readSkipped(): string[] {
	try {
		const saved = JSON.parse(localStorage.getItem(SKIPPED_KEY) ?? '[]');
		return Array.isArray(saved) ? saved : [];
	} catch {
		return [];
	}
}

// Setup steps the viewer chose to skip; only a per-browser convenience, so a blocked read just means nothing is skipped
function createSkippedStore() {
	let steps = $state<string[]>(typeof window === 'undefined' ? [] : readSkipped());

	function persist() {
		try {
			localStorage.setItem(SKIPPED_KEY, JSON.stringify(steps));
		} catch {
			// Remembering a skipped step is a convenience only
		}
	}

	return {
		get steps() {
			return steps;
		},
		skip(step: string) {
			if (!steps.includes(step)) steps = [...steps, step];
			persist();
		},
		unskip(step: string) {
			steps = steps.filter((s) => s !== step);
			persist();
		}
	};
}

export const skippedSteps = createSkippedStore();

// A remembered on/off fact about the setup; a blocked read just means the default
function createFlagStore(key: string) {
	let on = $state(false);
	try {
		on = typeof window !== 'undefined' && localStorage.getItem(key) === '1';
	} catch {
		// Fall back to off
	}

	return {
		get value() {
			return on;
		},
		set(value: boolean) {
			on = value;
			try {
				localStorage.setItem(key, value ? '1' : '0');
			} catch {
				// Remembering the choice is a convenience only
			}
		}
	};
}

// The setup of a new Marmot was shown on Home in this browser
export const setupBegun = createFlagStore('marmot.home.setup-begun');

// It is over here: every step is done or skipped, or there was nothing to ask when Home was first opened. The list of steps before it wrote the same key when somebody hid it
export const setupOver = createFlagStore('marmot.home.setup-hidden');

// What that list wrote when somebody removed it for good
if (createFlagStore('marmot.home.setup-removed').value) setupOver.set(true);
