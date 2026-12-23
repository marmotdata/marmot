const KEY = 'marmot:ask';

/** Keeps the conversation an ?ask= link names until someone is signed in to open it, since signing in leaves the page and may leave Marmot. */
export function keepLink(id: string | null): void {
	if (!id?.trim()) return;
	try {
		sessionStorage.setItem(KEY, id.trim());
	} catch {
		// Private windows may refuse storage; the link then opens Marmot without its conversation
	}
}

/** The conversation a link named, given once. */
export function takeLink(): string {
	try {
		const id = sessionStorage.getItem(KEY) ?? '';
		sessionStorage.removeItem(KEY);
		return id;
	} catch {
		return '';
	}
}

/** The address without what the link asked for, so a reload or a copied address does not open it again. */
export function withoutLink(url: Pick<URL, 'pathname' | 'search' | 'hash'>): string {
	const params = new URLSearchParams(url.search);
	params.delete('ask');
	const query = params.toString();
	return url.pathname + (query ? `?${query}` : '') + url.hash;
}
