import { writable } from 'svelte/store';

/** The hosted AI clients that this Marmot lets people sign in from, by host. Null until the server has said. */
export const signInHosts = writable<string[] | null>(null);
