/// <reference types="@marmotdata/svelte" />
// See https://svelte.dev/docs/kit/types#app.d.ts
// for information about these interfaces
declare global {
	namespace App {
		interface Error {
			message: string;
			/** The API's reference for the failed request, shown so it can be quoted to an admin */
			requestId?: string;
		}
		// interface Locals {}
		// interface PageData {}
		interface PageState {
			/** A press on another page led here, so what it opened takes the focus */
			opened?: boolean;
		}
		// interface Platform {}
	}
}

export {};
