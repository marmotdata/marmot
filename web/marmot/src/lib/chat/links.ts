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

/** The platform an address asks to link an account on, as the bot's button does, when it is one with a bot and the person has no account linked there. It only ever names a platform: whose account it is comes from the code the person sends. */
export const platformToLink = (
	asked: string | null,
	platforms: { provider: string; connected: boolean }[],
	links: ChatLink[]
): string =>
	platforms.find(
		(p) => p.provider === asked && p.connected && !links.some((l) => l.provider === asked)
	)?.provider ?? '';
