import { registerProviders } from '@marmotdata/icons';
import { m } from '#lib/paraglide/messages.js';

// What each chat platform needs in the console: its name, the three steps that make a bot and the tokens to paste. A new platform is one more entry here and its messages. Which of them are on offer is for the server to say.

export interface TokenField {
	key: 'bot_token' | 'app_token';
	label: () => string;
	/** How the token starts, when the platform gives it a fixed start, so a mixed-up pair is caught before it is sent. */
	prefix?: string;
}

export interface PlatformStep {
	heading: () => string;
	body: () => string;
	/** Where the step is done. */
	link?: { label: () => string; href: string };
	/** The step is done at the address the server gives, which fills in the platform's form. Its label, and that of the text to paste when the form stayed empty. */
	create?: { open: () => string; copy: () => string };
	field?: TokenField;
	/** The step's link comes from the check of the tokens. */
	invite?: boolean;
}

export interface Platform {
	id: string;
	name: () => string;
	/** What goes in front of a channel's name. */
	channelPrefix: string;
	/** How a channel gets into the list to choose from. */
	noChannels: () => string;
	/** What people have to know to ask in a channel, where a plain mention is not enough. */
	asking?: () => string;
	steps: PlatformStep[];
}

// The design system has no Telegram mark
registerProviders({
	telegram: {
		name: 'Telegram',
		light: {
			width: 256,
			height: 256,
			body: '<circle cx="128" cy="128" r="128" fill="#26a5e4"/><path fill="#fff" d="M57.94 126.648q55.98-24.384 74.64-32.152c35.56-14.786 42.94-17.354 47.76-17.441c1.06-.017 3.42.245 4.96 1.49c1.28 1.05 1.64 2.47 1.82 3.467c.16.996.38 3.266.2 5.038c-1.92 20.24-10.26 69.356-14.5 92.026c-1.78 9.592-5.32 12.808-8.74 13.122c-7.44.684-13.08-4.912-20.28-9.63c-11.26-7.386-17.62-11.982-28.56-19.188c-12.64-8.328-4.44-12.906 2.76-20.386c1.88-1.958 34.64-31.748 35.26-34.45c.08-.338.16-1.598-.6-2.262c-.74-.666-1.84-.438-2.64-.258c-1.14.256-19.12 12.152-54 35.686c-5.1 3.508-9.72 5.218-13.88 5.128c-4.56-.098-13.36-2.584-19.9-4.708c-8-2.606-14.38-3.984-13.82-8.41c.28-2.304 3.46-4.662 9.52-7.072"/>'
		},
		tone: 'artwork'
	}
});

export const platforms: Platform[] = [
	{
		id: 'discord',
		name: m.chat_platform_discord,
		channelPrefix: '#',
		noChannels: m.chat_no_channels_discord,
		steps: [
			{
				heading: m.chat_discord_create,
				body: m.chat_discord_create_body,
				link: { label: m.chat_discord_open, href: 'https://discord.com/developers/applications' }
			},
			{
				heading: m.chat_discord_token,
				body: m.chat_discord_token_body,
				field: { key: 'bot_token', label: m.chat_bot_token }
			},
			{ heading: m.chat_discord_invite, body: m.chat_discord_invite_body, invite: true }
		]
	},
	{
		id: 'slack',
		name: m.chat_platform_slack,
		channelPrefix: '#',
		noChannels: m.chat_no_channels_slack,
		steps: [
			{
				heading: m.chat_slack_create,
				body: m.chat_slack_create_body,
				create: { open: m.chat_slack_open, copy: m.chat_slack_copy_manifest }
			},
			{
				heading: m.chat_slack_bot_token,
				body: m.chat_slack_bot_token_body,
				field: { key: 'bot_token', label: m.chat_bot_token, prefix: 'xoxb-' }
			},
			{
				heading: m.chat_slack_app_token,
				body: m.chat_slack_app_token_body,
				field: { key: 'app_token', label: m.chat_app_token, prefix: 'xapp-' }
			}
		]
	},
	{
		id: 'telegram',
		name: m.chat_platform_telegram,
		channelPrefix: '',
		noChannels: m.chat_no_channels_telegram,
		asking: m.chat_channel_answers_telegram,
		steps: [
			{
				heading: m.chat_telegram_open_botfather,
				body: m.chat_telegram_open_botfather_body,
				link: { label: m.chat_telegram_open, href: 'https://t.me/BotFather' }
			},
			{ heading: m.chat_telegram_newbot, body: m.chat_telegram_newbot_body },
			{
				heading: m.chat_telegram_token,
				body: m.chat_telegram_token_body,
				field: { key: 'bot_token', label: m.chat_bot_token }
			}
		]
	}
];

export const platformOf = (id: string) => platforms.find((p) => p.id === id);

export interface PlatformRow<C> {
	platform: Platform;
	connection: C | null;
}

/** One row for each platform on offer and one for each bot, in the server's order. A bot on a platform no longer on offer keeps its row, so it can still be disconnected. */
export function platformRows<C extends { provider: string }>(
	offered: { provider: string }[],
	connections: C[]
): PlatformRow<C>[] {
	const ids = [...new Set([...offered, ...connections].map((x) => x.provider))];
	return ids.flatMap((id): PlatformRow<C>[] => {
		const platform = platformOf(id);
		if (!platform) return [];
		const mine = connections.filter((c) => c.provider === id);
		return mine.length
			? mine.map((connection) => ({ platform, connection }))
			: [{ platform, connection: null }];
	});
}

export const platformName = (id: string) => platformOf(id)?.name() ?? id;

/** A channel's name as people on the platform write it. */
export const channelLabel = (provider: string, name: string) =>
	`${platformOf(provider)?.channelPrefix ?? ''}${name}`;

export const tokenFields = (p: Platform): TokenField[] =>
	p.steps.flatMap((s) => (s.field ? [s.field] : []));

/** What is wrong with a pasted token that can be told without asking the platform, or nothing. */
export function tokenProblem(field: TokenField, value: string): string {
	const token = value.trim();
	if (!token || !field.prefix || token.startsWith(field.prefix)) return '';
	return m.chat_token_prefix({ prefix: field.prefix });
}
