// The tags of an entry as a page shows them: a source may have stored one twice or an empty one, and a keyed list cannot hold two alike.
export function shownTags(tags: string[] | null | undefined): string[] {
	return [...new Set(tags ?? [])].filter((tag) => tag !== '');
}
