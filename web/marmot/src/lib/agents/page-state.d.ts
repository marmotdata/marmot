// The agent pages' share of SvelteKit's page state, which merges into App.PageState.
declare global {
	namespace App {
		interface PageState {
			/** The agent editor opens on a schedule, as "Repeat on a schedule" on a one-off agent asks. */
			repeat?: boolean;
		}
	}
}

export {};
