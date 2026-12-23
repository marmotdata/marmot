import type { ChatLink } from './api.ts';

/** The account a code has just linked: one on the platform that was not there before, or was linked again since. */
export function newLink(
	before: ChatLink[],
	now: ChatLink[],
	provider: string
): ChatLink | undefined {
	return now.find(
		(l) =>
			l.provider === provider && !before.some((b) => b.id === l.id && b.created_at === l.created_at)
	);
}
