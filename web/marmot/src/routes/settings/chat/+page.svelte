<script lang="ts">
	import { onMount } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import type { MmSwitchDetail } from '@marmotdata/elements/classes/switch.js';
	import type { MenuSelectDetail } from '@marmotdata/elements/classes/menu.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { formatDate } from '#lib/utils/format.ts';
	import {
		AGENT_EVENTS,
		disconnectBot,
		getSettings,
		listConnections,
		listDestinations,
		listLinks,
		removeDestination,
		saveSettings,
		sendTest,
		unlinkAccount,
		updateDestination,
		type ChatConnection,
		type ChatConnections,
		type ChatDestination,
		type ChatLink,
		type ChatSettings
	} from '#lib/chat/api.ts';
	import {
		channelLabel,
		platformName,
		platforms,
		platformOf,
		type Platform
	} from '#lib/chat/platforms.ts';
	import ConnectBlade from '#components/settings/chat/ConnectBlade.svelte';
	import AddChannelBlade from '#components/settings/chat/AddChannelBlade.svelte';

	// Where people talk to Marmot outside the console: one row a platform, then the channels it uses and whose chat accounts are linked. The layout sees to people who may not manage it.

	const POLL_MS = 10_000;

	let chat = $state<ChatConnections | null>(null);
	let error = $state('');
	let destinations = $state<ChatDestination[] | null>(null);
	let destinationsError = $state('');
	let links = $state<ChatLink[] | null>(null);
	let linksError = $state('');
	let settings = $state<ChatSettings | null>(null);
	let settingsError = $state('');
	let connecting = $state<{ platform: Platform; connection: ChatConnection | null } | null>(null);
	let adding = $state(false);

	let connections = $derived(chat?.connections ?? []);
	let canConnect = $derived(!!chat?.enabled && !chat.needs_encryption_key);
	// A platform has one row until the configuration and this page each connect a bot to it
	let rows = $derived(
		platforms.flatMap((platform): { platform: Platform; connection: ChatConnection | null }[] => {
			const mine = connections.filter((c) => c.provider === platform.id);
			return mine.length
				? mine.map((connection) => ({ platform, connection }))
				: [{ platform, connection: null }];
		})
	);
	let noAddress = $derived(connections.some((c) => !c.link_base));

	// On a phone a channel's switches stand under its name, which beside them would have no room
	const phone = new MediaQuery('max-width: 40rem', false);

	const messageOf = (err: unknown, fallback: string) =>
		err instanceof Error ? err.message : fallback;

	async function load() {
		error = '';
		try {
			chat = await listConnections();
		} catch (err) {
			error = messageOf(err, m.chat_load_error());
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
			destinationsError = messageOf(err, m.chat_channels_error());
		}
	}

	async function loadLinks() {
		linksError = '';
		try {
			links = (await Promise.all(connections.map((c) => listLinks(c.id)))).flat();
		} catch (err) {
			linksError = messageOf(err, m.chat_links_error());
		}
	}

	async function loadSettings() {
		settingsError = '';
		try {
			settings = await getSettings();
		} catch (err) {
			settingsError = messageOf(err, m.chat_settings_error());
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
			toasts.error(messageOf(err, m.chat_settings_save_error()));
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
			toasts.error(messageOf(err, m.chat_disconnect_error()));
		}
	}

	async function change(d: ChatDestination, next: Partial<ChatDestination>) {
		const set = (value: ChatDestination) =>
			(destinations = destinations?.map((x) => (x.id === d.id ? value : x)) ?? null);
		set({ ...d, ...next });
		try {
			await updateDestination(d, next);
		} catch (err) {
			set(d);
			toasts.error(messageOf(err, m.chat_channel_save_error()));
		}
	}

	async function test(d: ChatDestination) {
		const channel = channelLabel(d.provider, d.channel_name);
		try {
			await sendTest(d.connection_id, d.channel_id);
			toasts.success(m.chat_test_sent({ channel }));
		} catch (err) {
			toasts.error(messageOf(err, m.chat_test_error()));
		}
	}

	async function remove(d: ChatDestination) {
		const channel = channelLabel(d.provider, d.channel_name);
		const ok = await MmConfirmDialog.confirm({
			heading: m.chat_channel_remove_heading({ channel }),
			body: m.chat_channel_remove_body(),
			confirmLabel: m.chat_channel_remove(),
			confirmIcon: 'delete',
			tone: 'danger'
		});
		if (!ok) return;
		try {
			await removeDestination(d);
			destinations = destinations?.filter((x) => x.id !== d.id) ?? null;
			toasts.success(m.chat_channel_removed({ channel }));
		} catch (err) {
			toasts.error(messageOf(err, m.chat_channel_remove_error()));
		}
	}

	async function unlink(link: ChatLink) {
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
			toasts.error(messageOf(err, m.chat_unlink_error()));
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
					<mm-list aria-label={m.chat_channels()}>
						{#each destinations as d (d.id)}
							{@const channel = channelLabel(d.provider, d.channel_name)}
							{#snippet switches()}
								<mm-switch
									label={m.chat_channel_answers_short()}
									checked={d.answers}
									onmm-change={(e: CustomEvent<MmSwitchDetail>) =>
										change(d, { answers: e.detail.checked })}
								></mm-switch>
								<mm-switch
									label={m.chat_channel_updates_short()}
									checked={d.events.length > 0}
									onmm-change={(e: CustomEvent<MmSwitchDetail>) =>
										change(d, { events: e.detail.checked ? AGENT_EVENTS : [] })}
								></mm-switch>
							{/snippet}
							<mm-list-item>
								<mm-provider-logo
									slot="start"
									provider={d.provider}
									size={20}
									label={platformName(d.provider)}
								></mm-provider-logo>
								{channel}
								{#if d.last_error}
									<mm-status-pill slot="badges" status="danger" icon="error">
										{m.chat_channel_failed()}
									</mm-status-pill>
								{/if}
								<div slot="secondary" class="mm-stack" style="--mm-gap: var(--space-2)">
									<span>
										{d.workspace_name
											? m.chat_channel_team_in({ team: d.team_name, workspace: d.workspace_name })
											: m.chat_channel_team_line({ team: d.team_name })}
									</span>
									{#if d.last_error}<span>{d.last_error}</span>{/if}
									{#if phone.current}{@render switches()}{/if}
								</div>
								<div slot="end" class="mm-cluster" style="--mm-gap: var(--space-5)">
									{#if !phone.current}{@render switches()}{/if}
									<mm-menu-button
										variant="ghost"
										size="sm"
										icon="more-horiz"
										icon-only
										label={m.chat_actions_for({ name: channel })}
										placement="bottom-end"
									>
										<mm-menu
											label={m.chat_actions_for({ name: channel })}
											onmm-select={(e: CustomEvent<MenuSelectDetail>) =>
												e.detail.value === 'test' ? test(d) : remove(d)}
										>
											<mm-menu-item value="test" icon="chat">{m.chat_test()}</mm-menu-item>
											<mm-menu-separator></mm-menu-separator>
											<mm-menu-item value="remove" icon="delete" danger>
												{m.chat_channel_remove()}
											</mm-menu-item>
										</mm-menu>
									</mm-menu-button>
								</div>
							</mm-list-item>
						{/each}
					</mm-list>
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

{#if connecting && platformOf(connecting.platform.id)}
	<ConnectBlade
		platform={connecting.platform}
		connection={connecting.connection}
		onclose={() => (connecting = null)}
		onsaved={saved}
	/>
{/if}
{#if adding && connections.length}
	<AddChannelBlade
		{connections}
		onclose={() => (adding = false)}
		onadded={(channel) => {
			adding = false;
			toasts.success(m.chat_channel_added({ channel }));
			void loadDestinations();
		}}
	/>
{/if}
