<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import '@marmotdata/elements/drawer.js';
	import '@marmotdata/elements/combobox.js';
	import '@marmotdata/elements/fieldset.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import type { MmCheckedDetail } from '@marmotdata/elements/classes/checkbox.js';
	import { fetchApi } from '#lib/api.ts';
	import { ApiError, throwApiError } from '#lib/stores/toast.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { TeamRow } from '#lib/teams/types.ts';
	import {
		addDestination,
		AGENT_EVENTS,
		chatErrorWords,
		listChannels,
		listTeamChannels,
		type ChatChannel
	} from '#lib/chat/api.ts';
	import EmptyTeamNote from './EmptyTeamNote.svelte';
	import { channelLabel, platformName, platformOf } from '#lib/chat/platforms.ts';

	// Gives a channel to a team: whose access answers there are held to, and whether Marmot answers, posts what the team's agents do, or both. It says who sees that before anything is saved.
	let {
		bots,
		team: fixed,
		onclose,
		onadded,
		onjoined
	}: {
		/** The bots to choose from, each with the workspace or server it is in. */
		bots: { id: string; provider: string; place: string }[];
		/** The team the channel is for, when that is settled. */
		team?: Pick<TeamRow, 'id' | 'name' | 'created_via_sso' | 'member_count'>;
		onclose: () => void;
		onadded: (channel: string) => void;
		/** The person joined the team, which nobody was in. */
		onjoined?: () => void;
	} = $props();

	let connectionId = $state(untrack(() => bots[0].id));
	let channelId = $state('');
	let teamId = $state(untrack(() => fixed?.id ?? ''));
	let answers = $state(true);
	let updates = $state(false);
	let results = $state(false);
	let outsideOk = $state(false);

	const POLL_MS = 5_000;

	let channels = $state<ChatChannel[]>([]);
	// Marmot hears of a new channel by itself here, so the list is kept fresh instead of offering to look again
	let seenOnly = $state(false);
	let loadingChannels = $state(true);
	let channelsError = $state('');
	let teams = $state<TeamRow[] | null>(null);
	let teamsError = $state('');
	let tried = $state(false);
	let error = $state('');
	let saving = $state(false);

	let bot = $derived(bots.find((b) => b.id === connectionId) ?? bots[0]);
	let channel = $derived(channels.find((c) => c.id === channelId));
	let channelName = $derived(channel ? channelLabel(bot.provider, channel.name) : '');
	let outside = $derived(!!channel?.external);
	let team = $derived(fixed ?? teams?.find((t) => t.id === teamId));

	// Whoever manages a team's channels may not manage the bot
	const channelsOf = (id: string) => (fixed ? listTeamChannels(fixed.id, id) : listChannels(id));

	async function loadChannels() {
		const mine = connectionId;
		loadingChannels = true;
		channelsError = '';
		try {
			const found = await channelsOf(mine);
			if (mine !== connectionId) return;
			channels = found.channels;
			seenOnly = !!found.seen_only;
		} catch (err) {
			if (mine === connectionId) channelsError = chatErrorWords(err, m.chat_channels_error());
		} finally {
			if (mine === connectionId) loadingChannels = false;
		}
	}

	async function refreshSeen() {
		const mine = connectionId;
		if (!seenOnly || document.hidden) return;
		try {
			const found = await channelsOf(mine);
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
			teams = ((await res.json()) as { teams?: TeamRow[] }).teams ?? [];
		} catch (err) {
			teamsError = chatErrorWords(err, m.chat_teams_error());
		}
	}

	onMount(() => {
		loadChannels();
		if (!fixed) loadTeams();
		const timer = setInterval(refreshSeen, POLL_MS);
		return () => clearInterval(timer);
	});

	async function add(e: Event) {
		e.preventDefault();
		tried = true;
		error = '';
		if (saving || !channelId || !teamId || !(answers || updates) || (outside && !outsideOk)) return;
		saving = true;
		try {
			await addDestination(teamId, {
				connection_id: connectionId,
				channel_id: channelId,
				answers,
				events: updates ? AGENT_EVENTS : [],
				include_results: updates && results,
				...(outside ? { external_confirmed: true } : {})
			});
			onadded(channelName);
		} catch (err) {
			// It was shared since the list was read, so it is asked about now
			if (err instanceof ApiError && err.code === 'external_channel') {
				channels = channels.map((c) => (c.id === channelId ? { ...c, external: true } : c));
				tried = false;
			} else error = chatErrorWords(err, m.chat_channel_save_error());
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
		{#if bots.length > 1}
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
				{#each bots as b (b.id)}
					<mm-option value={b.id} label={platformName(b.provider)} description={b.place}
					></mm-option>
				{/each}
			</mm-select>
		{/if}

		{#if seenOnly && !channels.length}
			<mm-callout tone="info" compact>{platformOf(bot.provider)?.noChannels()}</mm-callout>
		{:else if channelsError || (!loadingChannels && !channels.length)}
			<mm-callout
				tone={channelsError ? 'danger' : 'info'}
				heading={channelsError ? m.chat_channels_error() : m.chat_no_channels()}
			>
				{channelsError || platformOf(bot.provider)?.noChannels()}
				<mm-button slot="actions" size="sm" icon="refresh" onclick={loadChannels}>
					{m.chat_channels_again()}
				</mm-button>
			</mm-callout>
		{:else}
			<mm-combobox
				label={m.chat_channel()}
				help={seenOnly ? platformOf(bot.provider)?.noChannels() : ''}
				required
				disabled={loadingChannels}
				value={channelId}
				placeholder={loadingChannels ? m.common_loading() : m.chat_channel_placeholder()}
				error={tried && !channelId ? m.chat_channel_required() : ''}
				onmm-change={(e: CustomEvent<MmValueDetail>) => {
					channelId = e.detail.value;
					outsideOk = false;
				}}
			>
				{#each channels as c (c.id)}
					<mm-option
						value={c.id}
						label={channelLabel(bot.provider, c.name)}
						description={[c.workspace_name, c.external && m.chat_channel_external()]
							.filter(Boolean)
							.join(' · ')}
					></mm-option>
				{/each}
			</mm-combobox>
		{/if}

		{#if fixed}
			<!-- The page is the team's -->
		{:else if teamsError}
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
				description={platformOf(bot.provider)?.asking?.() ?? ''}
				checked={answers}
				onmm-change={(e: CustomEvent<MmCheckedDetail>) => (answers = e.detail.checked)}
			></mm-checkbox>
			<mm-checkbox
				label={m.chat_channel_updates()}
				checked={updates}
				onmm-change={(e: CustomEvent<MmCheckedDetail>) => (updates = e.detail.checked)}
			></mm-checkbox>
			{#if updates}
				<mm-checkbox
					label={m.chat_channel_results()}
					description={m.chat_channel_results_description()}
					checked={results}
					onmm-change={(e: CustomEvent<MmCheckedDetail>) => (results = e.detail.checked)}
				></mm-checkbox>
			{/if}
		</mm-fieldset>

		{#if answers && team?.member_count === 0}
			<EmptyTeamNote
				{team}
				onjoined={() => {
					teams = teams?.map((t) => (t.id === team?.id ? { ...t, member_count: 1 } : t)) ?? null;
					onjoined?.();
				}}
			/>
		{/if}
		{#if outside}
			<mm-callout tone="warning" heading={m.chat_channel_external_heading()}></mm-callout>
			<mm-checkbox
				label={m.chat_channel_external_allow()}
				checked={outsideOk}
				error={tried && !outsideOk ? m.chat_channel_external_required() : ''}
				onmm-change={(e: CustomEvent<MmCheckedDetail>) => (outsideOk = e.detail.checked)}
			></mm-checkbox>
		{:else if channelName && (answers || updates)}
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
