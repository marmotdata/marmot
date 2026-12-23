import { listDestinations, listTeamDestinations, type ChatDestination } from '#lib/chat/api.ts';

/** The channels an agent of this person's can report to: those in use of the teams they are in, or of every team for an administrator. A team whose channels they may not see is left out. */
export async function reportChannels(
	teams: { id: string }[],
	admin: boolean
): Promise<ChatDestination[]> {
	const asked = admin ? [listDestinations()] : teams.map((t) => listTeamDestinations(t.id));
	const found = await Promise.allSettled(asked);
	return found.flatMap((r) => (r.status === 'fulfilled' ? r.value : [])).filter((d) => d.enabled);
}

/** Those whose channel, team or workspace has the words in its name. */
export function matchChannels(channels: ChatDestination[], query: string): ChatDestination[] {
	const words = query.trim().replace(/^#/, '').toLowerCase();
	return channels.filter((d) =>
		[d.channel_name, d.team_name, d.workspace_name].some((n) => n?.toLowerCase().includes(words))
	);
}

export function matchTeams<T extends { name: string }>(teams: T[], query: string): T[] {
	const words = query.trim().toLowerCase();
	return teams.filter((t) => t.name.toLowerCase().includes(words));
}
