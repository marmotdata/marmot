<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError, toasts } from '#lib/stores/toast.ts';
	import {
		chatErrorWords,
		listTeamDestinations,
		listWorkspaces,
		type ChatDestination,
		type ChatWorkspace
	} from '#lib/chat/api.ts';
	import type { TeamRow } from '#lib/teams/types.ts';
	import AddChannelBlade from '#components/chat/AddChannelBlade.svelte';
	import EmptyTeamNote from '#components/chat/EmptyTeamNote.svelte';
	import ChannelList from '#components/chat/ChannelList.svelte';
	import NoAccess from '#components/ui/NoAccess.svelte';

	// The chat channels a team uses: where Marmot answers with what the team may see, and posts what its agents did.
	let {
		team,
		members,
		onjoined
	}: {
		team: TeamRow;
		/** How many people are in the team, once known. */
		members?: number;
		onjoined: () => void;
	} = $props();

	let teamId = $derived(team.id);

	let workspaces = $state<ChatWorkspace[]>([]);
	let destinations = $state<ChatDestination[] | null>(null);
	let error = $state('');
	let refused = $state(false);
	let adding = $state(false);

	// A bot whose token no longer works has no channels to choose from
	let bots = $derived(
		workspaces
			.filter((w) => w.ok)
			.map((w) => ({ id: w.connection_id, provider: w.provider, place: w.name }))
	);

	async function load(id: string) {
		error = '';
		refused = false;
		try {
			const [found, chosen] = await Promise.all([listWorkspaces(id), listTeamDestinations(id)]);
			if (id !== team.id) return;
			workspaces = found;
			destinations = chosen;
		} catch (err) {
			if (id !== team.id) return;
			refused = err instanceof ApiError && err.status === 403;
			error = chatErrorWords(err, m.chat_channels_error());
		}
	}

	$effect(() => {
		destinations = null;
		void load(teamId);
	});
</script>

<mm-section heading={m.chat_channels()} description={m.chat_team_channels_description()}>
	{#if bots.length && destinations}
		<mm-button slot="actions" icon="add" onclick={() => (adding = true)}>
			{m.chat_channel_add()}
		</mm-button>
	{/if}
	{#if refused}
		<NoAccess compact thing={m.chat_team_channels_thing()} />
	{:else if error}
		<mm-callout tone="danger" heading={m.chat_channels_error()}>
			{error}
			<mm-button slot="actions" size="sm" icon="refresh" onclick={() => load(team.id)}>
				{m.common_retry()}
			</mm-button>
		</mm-callout>
	{:else if !destinations}
		<mm-skeleton loading count={2}></mm-skeleton>
	{:else if destinations.length}
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			{#if members === 0 && !adding && destinations.some((d) => d.answers)}
				<EmptyTeamNote {team} {onjoined} />
			{/if}
			<ChannelList bind:destinations />
		</div>
	{:else if bots.length}
		<p class="m-0 text-mm-text-2">{m.chat_team_channels_empty()}</p>
	{:else}
		<p class="m-0 text-mm-text-2">
			{m.chat_team_no_bot()}
			<mm-link href={resolve('/settings/chat')}>{m.chat_open_settings()}</mm-link>
		</p>
	{/if}
</mm-section>

{#if adding && bots.length}
	<AddChannelBlade
		{bots}
		team={{ ...team, member_count: members }}
		{onjoined}
		onclose={() => (adding = false)}
		onadded={(channel) => {
			adding = false;
			toasts.success(m.chat_channel_added({ channel }));
			void load(team.id);
		}}
	/>
{/if}
