<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import '@marmotdata/elements/drawer.js';
	import '@marmotdata/elements/combobox.js';
	import '@marmotdata/elements/fieldset.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import type { MmCheckedDetail } from '@marmotdata/elements/classes/checkbox.js';
	import { fetchApi } from '#lib/api.ts';
	import { throwApiError } from '#lib/stores/toast.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { Team } from '#lib/teams/types.ts';
	import {
		addDestination,
		AGENT_EVENTS,
		listChannels,
		type ChatChannel,
		type ChatConnection
	} from '#lib/chat/api.ts';
	import { channelLabel, platformName, platformOf } from '#lib/chat/platforms.ts';

	// Gives a channel to a team: whose access answers there are held to, and whether Marmot answers, posts what the team's agents do, or both. It says who sees that before anything is saved.
	let {
		connections,
		onclose,
		onadded
	}: {
		connections: ChatConnection[];
		onclose: () => void;
		onadded: (channel: string) => void;
	} = $props();

	let connectionId = $state(untrack(() => connections[0].id));
	let channelId = $state('');
	let teamId = $state('');
	let answers = $state(true);
	let updates = $state(false);

	const POLL_MS = 5_000;

	let channels = $state<ChatChannel[]>([]);
	// Marmot hears of a new channel by itself here, so the list is kept fresh instead of offering to look again
	let seenOnly = $state(false);
	let loadingChannels = $state(true);
	let channelsError = $state('');
	let teams = $state<Team[] | null>(null);
	let teamsError = $state('');
	let tried = $state(false);
	let error = $state('');
	let saving = $state(false);

	let connection = $derived(connections.find((c) => c.id === connectionId) ?? connections[0]);
	let channel = $derived(channels.find((c) => c.id === channelId));
	let channelName = $derived(channel ? channelLabel(connection.provider, channel.name) : '');
	let team = $derived(teams?.find((t) => t.id === teamId));

	async function loadChannels() {
		const mine = connectionId;
		loadingChannels = true;
		channelsError = '';
		try {
			const found = await listChannels(mine);
			if (mine !== connectionId) return;
			channels = found.channels;
			seenOnly = !!found.seen_only;
		} catch (err) {
			if (mine === connectionId)
				channelsError = err instanceof Error ? err.message : m.chat_channels_error();
		} finally {
			if (mine === connectionId) loadingChannels = false;
		}
	}

	async function refreshSeen() {
		const mine = connectionId;
		if (!seenOnly || document.hidden) return;
		try {
			const found = await listChannels(mine);
			if (mine === connectionId) channels = found.channels;
		} catch {
			// The list keeps what it last knew
		}
	}

	async function loadTeams() {
		teamsError = '';
		try {
			const res = await fetchApi('/teams?limit=100');
			if (!res.ok) await throwApiError(res);
			teams = ((await res.json()) as { teams?: Team[] }).teams ?? [];
		} catch (err) {
			teamsError = err instanceof Error ? err.message : m.chat_teams_error();
		}
	}

	onMount(() => {
		loadChannels();
		loadTeams();
		const timer = setInterval(refreshSeen, POLL_MS);
		return () => clearInterval(timer);
	});

	async function add(e: Event) {
		e.preventDefault();
		tried = true;
		error = '';
		if (saving || !channelId || !teamId || !(answers || updates)) return;
		saving = true;
		try {
			await addDestination(teamId, {
				connection_id: connectionId,
				channel_id: channelId,
				answers,
				events: updates ? AGENT_EVENTS : []
			});
			onadded(channelName);
		} catch (err) {
			error = err instanceof Error ? err.message : m.chat_channel_save_error();
		} finally {
			saving = false;
		}
	}
</script>

<mm-drawer open heading={m.chat_channel_add()} onmm-close={onclose}>
	<form
		id="add-chat-channel"
		class="mm-stack"
		style="--mm-gap: var(--space-5)"
		novalidate
		onsubmit={add}
	>
		{#if connections.length > 1}
			<mm-select
				label={m.chat_channel_where()}
				value={connectionId}
				onmm-change={(e: CustomEvent<MmValueDetail>) => {
					connectionId = e.detail.value;
					channelId = '';
					channels = [];
					seenOnly = false;
					loadChannels();
				}}
			>
				{#each connections as c (c.id)}
					<mm-option
						value={c.id}
						label={platformName(c.provider)}
						description={c.workspace_name || c.bot_name}
					></mm-option>
				{/each}
			</mm-select>
		{/if}

		{#if seenOnly && !channels.length}
			<mm-callout tone="info" compact>{platformOf(connection.provider)?.noChannels()}</mm-callout>
		{:else if channelsError || (!loadingChannels && !channels.length)}
			<mm-callout
				tone={channelsError ? 'danger' : 'info'}
				heading={channelsError ? m.chat_channels_error() : m.chat_no_channels()}
			>
				{channelsError || platformOf(connection.provider)?.noChannels()}
				<mm-button slot="actions" size="sm" icon="refresh" onclick={loadChannels}>
					{m.chat_channels_again()}
				</mm-button>
			</mm-callout>
		{:else}
			<mm-combobox
				label={m.chat_channel()}
				help={seenOnly ? platformOf(connection.provider)?.noChannels() : ''}
				required
				disabled={loadingChannels}
				value={channelId}
				placeholder={loadingChannels ? m.common_loading() : m.chat_channel_placeholder()}
				error={tried && !channelId ? m.chat_channel_required() : ''}
				onmm-change={(e: CustomEvent<MmValueDetail>) => (channelId = e.detail.value)}
			>
				{#each channels as c (c.id)}
					<mm-option
						value={c.id}
						label={channelLabel(connection.provider, c.name)}
						description={c.workspace_name ?? ''}
					></mm-option>
				{/each}
			</mm-combobox>
		{/if}

		{#if teamsError}
			<mm-callout tone="danger" heading={m.chat_teams_error()}>
				{teamsError}
				<mm-button slot="actions" size="sm" icon="refresh" onclick={loadTeams}>
					{m.common_retry()}
				</mm-button>
			</mm-callout>
		{:else if teams && !teams.length}
			<mm-callout tone="info" heading={m.chat_no_teams()}>
				{m.chat_no_teams_body()}
				<mm-button slot="actions" size="sm" href={resolve('/settings/teams')}>
					{m.chat_open_teams()}
				</mm-button>
			</mm-callout>
		{:else}
			<mm-select
				label={m.chat_channel_team()}
				help={m.chat_channel_team_help()}
				required
				value={teamId}
				error={tried && !teamId ? m.chat_channel_team_required() : ''}
				onmm-change={(e: CustomEvent<MmValueDetail>) => (teamId = e.detail.value)}
			>
				{#each teams ?? [] as t (t.id)}
					<mm-option value={t.id} label={t.name}></mm-option>
				{/each}
			</mm-select>
		{/if}

		<mm-fieldset
			label={m.chat_channel_does()}
			error={tried && !answers && !updates ? m.chat_channel_does_required() : ''}
		>
			<mm-checkbox
				label={m.chat_channel_answers()}
				checked={answers}
				onmm-change={(e: CustomEvent<MmCheckedDetail>) => (answers = e.detail.checked)}
			></mm-checkbox>
			<mm-checkbox
				label={m.chat_channel_updates()}
				checked={updates}
				onmm-change={(e: CustomEvent<MmCheckedDetail>) => (updates = e.detail.checked)}
			></mm-checkbox>
		</mm-fieldset>

		{#if channelName && (answers || updates)}
			<mm-callout
				tone="info"
				icon="visibility"
				heading={m.chat_audience_heading({ channel: channelName })}
			>
				{m.chat_audience_body()}
				{#if answers && team}{m.chat_audience_answers({ team: team.name })}{/if}
			</mm-callout>
		{/if}
		{#if error}
			<mm-callout tone="danger" heading={m.chat_channel_save_error()}>{error}</mm-callout>
		{/if}
	</form>
	<mm-button slot="footer" data-close="cancel">{m.common_cancel()}</mm-button>
	<mm-button slot="footer" variant="primary" type="submit" form="add-chat-channel" loading={saving}>
		{m.chat_channel_add()}
	</mm-button>
</mm-drawer>
