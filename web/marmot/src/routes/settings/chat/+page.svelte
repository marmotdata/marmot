<script lang="ts">
	import { onMount } from 'svelte';
	import type { MmSwitchDetail } from '@marmotdata/elements/classes/switch.js';
	import type { MenuSelectDetail } from '@marmotdata/elements/classes/menu.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatDate } from '#lib/utils/format.ts';
	import { fetchApi } from '#lib/api.ts';
	import type { TeamRow } from '#lib/teams/types.ts';
	import {
		chatErrorWords,
		disconnectBot,
		getSettings,
		listConnections,
		listDestinations,
		listLinks,
		listPlatforms,
		saveSettings,
		unlinkAccount,
		type ChatConnection,
		type ChatConnections,
		type ChatDestination,
		type ChatLinkedUser,
		type ChatPlatformOffer,
		type ChatSettings
	} from '#lib/chat/api.ts';
	import { platformName, platformRows, type PlatformRow } from '#lib/chat/platforms.ts';
	import ConnectBlade from '#components/settings/chat/ConnectBlade.svelte';
	import AddChannelBlade from '#components/chat/AddChannelBlade.svelte';
	import ChannelList from '#components/chat/ChannelList.svelte';

	// Where people talk to Marmot outside the console: one row a platform, then the channels it uses and whose chat accounts are linked. The layout sees to people who may not manage it.

	const POLL_MS = 10_000;

	let chat = $state<ChatConnections | null>(null);
	let error = $state('');
	let destinations = $state<ChatDestination[] | null>(null);
	let destinationsError = $state('');
	let emptyTeams = $state<TeamRow[]>([]);
	let links = $state<ChatLinkedUser[] | null>(null);
	let linksError = $state('');
	let settings = $state<ChatSettings | null>(null);
	let settingsError = $state('');
	let offers = $state<ChatPlatformOffer[]>([]);
	let connecting = $state<PlatformRow<ChatConnection> | null>(null);
	let adding = $state(false);

	let connections = $derived(chat?.connections ?? []);
	let canConnect = $derived(!!chat?.enabled && !chat.needs_encryption_key);
	let rows = $derived(platformRows(offers, connections));
	let noAddress = $derived(connections.some((c) => !c.link_base));

	async function load() {
		error = '';
		try {
			[offers, chat] = await Promise.all([listPlatforms(), listConnections()]);
		} catch (err) {
			error = chatErrorWords(err, m.chat_load_error());
			return;
		}
		if (chat.connections.length) {
			void loadDestinations();
			void loadLinks();
			void loadSettings();
		}
	}

	async function loadDestinations() {
		destinationsError = '';
		try {
			destinations = await listDestinations();
		} catch (err) {
			destinationsError = chatErrorWords(err, m.chat_channels_error());
			return;
		}
		void loadEmptyTeams([...new Set(destinations.map((d) => d.team_id))]);
	}

	// A team whose size cannot be read is not marked: the list is of use without it
	async function loadEmptyTeams(ids: string[]) {
		const teams = await Promise.all(
			ids.map(async (id): Promise<TeamRow | null> => {
				try {
					const res = await fetchApi(`/teams/${encodeURIComponent(id)}`);
					return res.ok ? await res.json() : null;
				} catch {
					return null;
				}
			})
		);
		emptyTeams = teams.filter((t) => t?.member_count === 0) as TeamRow[];
	}

	async function loadLinks() {
		linksError = '';
		try {
			links = (await Promise.all(connections.map((c) => listLinks(c.id)))).flat();
		} catch (err) {
			linksError = chatErrorWords(err, m.chat_links_error());
		}
	}

	async function loadSettings() {
		settingsError = '';
		try {
			settings = await getSettings();
		} catch (err) {
			settingsError = chatErrorWords(err, m.chat_settings_error());
		}
	}

	async function setApprove(on: boolean) {
		const before = settings;
		if (!before) return;
		settings = { ...before, approve_from_chat: on };
		try {
			settings = await saveSettings({ approve_from_chat: on });
		} catch (err) {
			settings = before;
			toasts.error(chatErrorWords(err, m.chat_settings_save_error()));
		}
	}

	onMount(() => {
		void load();
		// A bot that has just been connected, or has lost its connection, says so without a refresh
		const timer = setInterval(() => {
			if (!connections.length || document.hidden) return;
			listConnections().then(
				(next) => (chat = next),
				() => {} // The page keeps what it last knew
			);
		}, POLL_MS);
		return () => clearInterval(timer);
	});

	function saved(connection: ChatConnection) {
		const platform = platformName(connection.provider);
		toasts.success(
			connecting?.connection ? m.chat_token_replaced({ platform }) : m.chat_connected({ platform })
		);
		connecting = null;
		void load();
	}

	async function disconnect(connection: ChatConnection) {
		const platform = platformName(connection.provider);
		const ok = await MmConfirmDialog.confirm({
			heading: m.chat_disconnect_heading({ platform }),
			body: m.chat_disconnect_body({ platform }),
			confirmLabel: m.chat_disconnect_platform({ platform }),
			confirmIcon: 'link-off',
			tone: 'danger'
		});
		if (!ok) return;
		try {
			await disconnectBot(connection.id);
			toasts.success(m.chat_disconnected({ platform }));
			await load();
		} catch (err) {
			toasts.error(chatErrorWords(err, m.chat_disconnect_error()));
		}
	}

	async function unlink(link: ChatLinkedUser) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.chat_unlink_heading({ name: link.user_name }),
			body: m.chat_unlink_body({ platform: platformName(link.provider) }),
			confirmLabel: m.chat_unlink(),
			confirmIcon: 'link-off',
			tone: 'danger'
		});
		if (!ok) return;
		try {
			await unlinkAccount(link.id);
			links = links?.filter((l) => l.id !== link.id) ?? null;
			toasts.success(m.chat_unlinked({ name: link.user_name }));
		} catch (err) {
			toasts.error(chatErrorWords(err, m.chat_unlink_error()));
		}
	}

	const botLine = (c: ChatConnection) =>
		c.workspace_name ? m.chat_bot_in({ bot: c.bot_name, workspace: c.workspace_name }) : c.bot_name;
</script>

<svelte:head>
	<title>{m.settings_chat()} · {m.settings_title()}</title>
</svelte:head>

{#snippet failed(heading: string, message: string, retry: () => void)}
	<mm-callout tone="danger" {heading}>
		{message}
		<mm-button slot="actions" size="sm" icon="refresh" onclick={retry}>
			{m.common_retry()}
		</mm-button>
	</mm-callout>
{/snippet}

<div class="mm-stack" style="--mm-gap: var(--space-6)">
	<mm-page-header heading={m.settings_chat()} compact description={m.chat_page_description()}
	></mm-page-header>

	{#if error}
		{@render failed(m.chat_load_error(), error, load)}
	{:else if !chat}
		<mm-skeleton loading count={3}></mm-skeleton>
	{:else}
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			{#if !chat.enabled}
				<mm-callout tone="info" compact>{m.chat_off()}</mm-callout>
			{:else if chat.needs_encryption_key}
				<mm-callout tone="warning" heading={m.chat_needs_key_heading()}>
					{m.chat_needs_key_body()}
				</mm-callout>
			{/if}

			<mm-list aria-label={m.chat_platforms()}>
				{#each rows as { platform, connection } (connection?.id ?? platform.id)}
					<mm-list-item>
						<mm-provider-logo slot="start" provider={platform.id} size={20} decorative
						></mm-provider-logo>
						{platform.name()}
						{#if connection && connection.state !== 'listening'}
							<mm-status-pill
								slot="badges"
								status={connection.state === 'failed' ? 'danger' : 'neutral'}
								icon={connection.state === 'failed' ? 'error' : 'schedule'}
							>
								{connection.state === 'failed' ? m.chat_state_failed() : m.chat_state_connecting()}
							</mm-status-pill>
						{/if}
						<span slot="secondary" class="mm-stack" style="--mm-gap: 0">
							<span>{connection ? botLine(connection) : m.chat_not_connected()}</span>
							{#if connection?.last_error && connection.state === 'failed'}
								<span>{connection.last_error}</span>
							{/if}
							{#if connection?.provided}<span>{m.chat_provided()}</span>{/if}
						</span>
						{#if !connection}
							<mm-button
								slot="end"
								size="sm"
								disabled={!canConnect}
								onclick={() => (connecting = { platform, connection: null })}
							>
								{m.chat_connect_platform({ platform: platform.name() })}
							</mm-button>
						{:else if !connection.provided}
							<mm-menu-button
								slot="end"
								variant="ghost"
								size="sm"
								icon="more-horiz"
								icon-only
								label={m.chat_actions_for({ name: platform.name() })}
								placement="bottom-end"
							>
								<mm-menu
									label={m.chat_actions_for({ name: platform.name() })}
									onmm-select={(e: CustomEvent<MenuSelectDetail>) =>
										e.detail.value === 'token'
											? (connecting = { platform, connection })
											: disconnect(connection)}
								>
									<mm-menu-item value="token" icon="key">{m.chat_replace_token()}</mm-menu-item>
									<mm-menu-separator></mm-menu-separator>
									<mm-menu-item value="disconnect" icon="link-off" danger>
										{m.chat_disconnect_platform({ platform: platform.name() })}
									</mm-menu-item>
								</mm-menu>
							</mm-menu-button>
						{/if}
					</mm-list-item>
				{/each}
			</mm-list>

			{#if noAddress}
				<mm-callout tone="warning" compact>{m.chat_no_address()}</mm-callout>
			{/if}
		</div>

		{#if connections.length}
			<mm-section heading={m.chat_channels()} description={m.chat_channels_description()}>
				<mm-button slot="actions" icon="add" onclick={() => (adding = true)}>
					{m.chat_channel_add()}
				</mm-button>
				{#if destinationsError}
					{@render failed(m.chat_channels_error(), destinationsError, loadDestinations)}
				{:else if !destinations}
					<mm-skeleton loading count={2}></mm-skeleton>
				{:else if !destinations.length}
					<p class="m-0 text-mm-text-2">{m.chat_channels_empty()}</p>
				{:else}
					<ChannelList
						bind:destinations
						teams
						empty={emptyTeams}
						onjoined={(id) => (emptyTeams = emptyTeams.filter((t) => t.id !== id))}
					/>
				{/if}
			</mm-section>

			<mm-section heading={m.chat_links()} description={m.chat_links_description()}>
				{#if linksError}
					{@render failed(m.chat_links_error(), linksError, loadLinks)}
				{:else if !links}
					<mm-skeleton loading count={2}></mm-skeleton>
				{:else if !links.length}
					<p class="m-0 text-mm-text-2">{m.chat_links_empty()}</p>
				{:else}
					<mm-list aria-label={m.chat_links()}>
						{#each links as link (link.id)}
							<mm-list-item
								secondary={m.chat_link_line({
									account: link.external_name,
									platform: platformName(link.provider),
									date: formatDate(link.created_at)
								})}
							>
								<mm-avatar slot="start" name={link.user_name} size={24}></mm-avatar>
								{link.user_name}
								<mm-button slot="end" size="sm" variant="ghost" onclick={() => unlink(link)}>
									{m.chat_unlink()}
								</mm-button>
							</mm-list-item>
						{/each}
					</mm-list>
				{/if}
			</mm-section>

			{#if settingsError}
				{@render failed(m.chat_settings_error(), settingsError, loadSettings)}
			{:else if settings}
				<mm-switch
					label={m.chat_approve()}
					description={m.chat_approve_description()}
					help={settings.approve_from_chat_from_config ? m.chat_provided() : ''}
					checked={settings.approve_from_chat}
					disabled={!!settings.approve_from_chat_from_config}
					onmm-change={(e: CustomEvent<MmSwitchDetail>) => setApprove(e.detail.checked)}
				></mm-switch>
			{/if}
		{/if}
	{/if}
</div>

{#if connecting}
	<ConnectBlade
		platform={connecting.platform}
		connection={connecting.connection}
		offer={offers.find((o) => o.provider === connecting?.platform.id)}
		onclose={() => (connecting = null)}
		onsaved={saved}
	/>
{/if}
{#if adding && connections.length}
	<AddChannelBlade
		bots={connections.map((c) => ({
			id: c.id,
			provider: c.provider,
			place: c.workspace_name || c.bot_name
		}))}
		onclose={() => (adding = false)}
		onadded={(channel) => {
			adding = false;
			toasts.success(m.chat_channel_added({ channel }));
			void loadDestinations();
		}}
	/>
{/if}
