import { fetchApi } from '#lib/api.ts';
import { ApiError, throwApiError } from '#lib/stores/toast.ts';
import { markReauthRequired, StepUpError } from '#lib/auth/stepUpApi.ts';
import { m } from '#lib/paraglide/messages.js';

// Every request about chat: the bots Marmot answers through, the channels teams chose and the chat accounts people linked. Tokens only ever go to the server, which never returns one.

/** A platform a bot can be connected on. */
export interface ChatPlatformOffer {
	provider: string;
	/** The app to create there, as JSON, where the platform takes one. */
	app_manifest?: string;
	/** Opens the platform's page for creating the app, with the manifest filled in. */
	create_url?: string;
}

/** What chat can do here, as everyone may see it. */
export interface ChatStatus {
	/** False when chat is turned off in the server's configuration. */
	enabled: boolean;
	platforms: { provider: string; connected: boolean; listening: boolean }[];
}

/** One bot on one platform. */
export interface ChatConnection {
	id: string;
	provider: string;
	/** The bot's name on the platform, such as @marmot. */
	bot_name: string;
	/** The Slack workspace or Discord server it is in, empty where the platform has none. */
	workspace_name: string;
	/** Set in the server's configuration, so it cannot be changed here. */
	provided: boolean;
	/** Whether the bot hears people now: `connecting` until the first contact, `failed` with last_error once it cannot. */
	state: 'listening' | 'connecting' | 'failed';
	last_error?: string;
	/** Where links in its messages lead, empty when Marmot does not know its own address. */
	link_base: string;
}

export interface ChatConnections {
	connections: ChatConnection[];
	/** False when chat is turned off in the server's configuration. */
	enabled: boolean;
	/** Tokens cannot be stored until the server has an encryption key. */
	needs_encryption_key: boolean;
}

export interface ChatTokens {
	bot_token: string;
	/** Slack's second token. */
	app_token?: string;
}

/** What the platform says about tokens that are not saved yet. */
export interface ChatCheck {
	/** Whether the bot can be connected as it is. */
	ok: boolean;
	bot_name?: string;
	workspace_name?: string;
	/** What is missing, each a sentence that says what to do. */
	problems: string[];
	/** Discord's address for adding the bot to a server. */
	invite_url?: string;
}

/** A channel the bot can post in. */
export interface ChatChannel {
	id: string;
	name: string;
	/** The server it is in, for a bot in several. */
	workspace_name?: string;
	/** People outside the company can read it. Only Slack says so. */
	external?: boolean;
}

export interface ChatChannels {
	channels: ChatChannel[];
	/** The platform cannot list its channels, so these are only the ones Marmot has seen the bot added to, as in Telegram. */
	seen_only?: boolean;
}

/** A channel bound to a team. */
export interface ChatDestination {
	id: string;
	team_id: string;
	team_name: string;
	provider: string;
	connection_id: string;
	channel_id: string;
	channel_name: string;
	workspace_name?: string;
	/** Marmot answers questions asked in the channel. */
	answers: boolean;
	enabled: boolean;
	/** What it hears of the team's agents; empty for nothing. */
	events: string[];
	/** Updates show the start of a result, where everyone in the team may read it, and not only that one is ready. */
	include_results: boolean;
	/** People outside the company can read it, so Marmot is silent there until external_confirmed. */
	external?: boolean;
	external_confirmed?: boolean;
	last_error?: string | null;
}

/** A connected bot, as someone choosing a channel sees it. */
export interface ChatWorkspace {
	connection_id: string;
	provider: string;
	name: string;
	/** Whether its token works. */
	ok: boolean;
	listening: boolean;
}

/** A chat account someone proved is theirs. */
export interface ChatLink {
	id: string;
	provider: string;
	workspace_name: string;
	/** The account's name on the platform. */
	external_name: string;
	created_at: string;
}

/** A linked account as an administrator sees it. */
export interface ChatLinkedUser extends ChatLink {
	user_id: string;
	user_name: string;
}

/** A code to send to the bot from the account to link. It works once. */
export interface ChatLinkCode {
	provider: string;
	/** What to send, code included. */
	command: string;
	/** Each opens a bot with the code filled in, on a platform that can. */
	urls?: { name: string; url: string }[];
	expires_at: string;
}

/** The choices that hold for every bot. */
export interface ChatSettings {
	/** Whether approvers may decide on a change from the direct message they get about it. */
	approve_from_chat: boolean;
	/** The server's configuration sets it, so it cannot be changed here. */
	approve_from_chat_from_config?: boolean;
}

/** What "agent updates" stands for: how a team's agents finished and what they proposed. */
export const AGENT_EVENTS = ['task_result', 'task_run_failed', 'task_proposal'];

async function send<T>(path: string, method = 'GET', body?: unknown): Promise<T> {
	const res = await fetchApi(path, {
		method,
		...(body === undefined ? {} : { body: JSON.stringify(body) })
	});
	if (!res.ok) await throwApiError(res);
	const text = await res.text();
	return (text ? JSON.parse(text) : undefined) as T;
}

const at = (id: string) => encodeURIComponent(id);
const connection = (id: string) => `/chat/connections/${at(id)}`;
const destination = (d: ChatDestination) => `/teams/${at(d.team_id)}/chat-destinations/${at(d.id)}`;

/** What went wrong, in words for whoever asked. A refusal for want of a recent sign-in is remembered, so the next try asks for one first. */
export function chatErrorWords(err: unknown, fallback: string): string {
	if (err instanceof ApiError && err.code === 'reauth_required') {
		markReauthRequired();
		return m.chat_sign_in_again();
	}
	if (err instanceof ApiError && err.code === 'own_sign_in_required') return m.chat_own_sign_in();
	// Its message is a code
	if (err instanceof StepUpError) return fallback;
	return err instanceof Error && err.message ? err.message : fallback;
}

export const getStatus = () => send<ChatStatus>('/chat/status');

export const listPlatforms = async () =>
	(await send<{ platforms: ChatPlatformOffer[] }>('/chat/platforms')).platforms;

export const listConnections = () => send<ChatConnections>('/chat/connections');

/** Checks tokens with the platform without saving them. With id, also that they are for the same bot. */
export const checkTokens = (provider: string, tokens: ChatTokens, id?: string) =>
	send<ChatCheck>('/chat/connections/verify', 'POST', { provider, ...tokens, id });

/** Connects a bot. The address this browser uses is kept for links in messages when the server has none of its own. */
export const connectBot = (provider: string, tokens: ChatTokens) =>
	send<ChatConnection>('/chat/connections', 'POST', {
		provider,
		...tokens,
		link_base: window.location.origin
	});

export const replaceTokens = (id: string, tokens: ChatTokens) =>
	send<ChatConnection>(connection(id), 'PUT', tokens);

export const disconnectBot = (id: string) => send<void>(connection(id), 'DELETE');

export const listChannels = (id: string) => send<ChatChannels>(`${connection(id)}/channels`);

/** The bots a team can choose a channel of. */
export const listWorkspaces = async (teamId: string) =>
	(await send<{ workspaces: ChatWorkspace[] }>(`/teams/${at(teamId)}/chat-workspaces`)).workspaces;

/** A bot's channels, for whoever manages the team's and may not manage the bot. */
export const listTeamChannels = (teamId: string, connectionId: string) =>
	send<ChatChannels>(`/teams/${at(teamId)}/chat-channels?connection_id=${at(connectionId)}`);

/** Posts a test message in a team's channel. */
export const sendTest = (d: ChatDestination) => send<void>(`${destination(d)}/test`, 'POST');

export const listDestinations = async () =>
	(await send<{ destinations: ChatDestination[] }>('/chat/destinations')).destinations;

export const listTeamDestinations = async (teamId: string) =>
	(await send<{ destinations: ChatDestination[] }>(`/teams/${at(teamId)}/chat-destinations`))
		.destinations;

export const addDestination = (
	teamId: string,
	input: {
		connection_id: string;
		channel_id: string;
		answers: boolean;
		events: string[];
		include_results: boolean;
		external_confirmed?: boolean;
	}
) => send<ChatDestination>(`/teams/${at(teamId)}/chat-destinations`, 'POST', input);

export const updateDestination = (
	d: ChatDestination,
	change: Partial<
		Pick<ChatDestination, 'answers' | 'events' | 'include_results' | 'external_confirmed'>
	>
) => send<ChatDestination>(destination(d), 'PUT', change);

export const removeDestination = (d: ChatDestination) => send<void>(destination(d), 'DELETE');

export const listLinks = async (connectionId: string) =>
	(await send<{ links: ChatLinkedUser[] }>(`${connection(connectionId)}/links`)).links;

export const listMyLinks = async () => (await send<{ links: ChatLink[] }>('/chat/links')).links;

export const createLinkCode = (provider: string) =>
	send<ChatLinkCode>('/chat/links/code', 'POST', { provider });

export const unlinkAccount = (id: string) => send<void>(`/chat/links/${at(id)}`, 'DELETE');

export const getSettings = () => send<ChatSettings>('/chat/settings');

export const saveSettings = (settings: Pick<ChatSettings, 'approve_from_chat'>) =>
	send<ChatSettings>('/chat/settings', 'PUT', settings);
