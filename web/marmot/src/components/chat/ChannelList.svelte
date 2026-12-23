<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import type { MmSwitchDetail } from '@marmotdata/elements/classes/switch.js';
	import type { MenuSelectDetail } from '@marmotdata/elements/classes/menu.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		AGENT_EVENTS,
		chatErrorWords,
		removeDestination,
		sendTest,
		updateDestination,
		type ChatDestination
	} from '#lib/chat/api.ts';
	import { channelLabel, platformName } from '#lib/chat/platforms.ts';
	import type { TeamRow } from '#lib/teams/types.ts';
	import EmptyTeamNote from './EmptyTeamNote.svelte';

	// The channels teams chose, each with what Marmot does there. Settings lists every team's and a team's page its own.
	let {
		destinations = $bindable(),
		teams = false,
		empty = [],
		onjoined
	}: {
		destinations: ChatDestination[];
		/** Whether to say which team each belongs to. */
		teams?: boolean;
		/** The teams nobody is in, for which Marmot cannot answer. */
		empty?: TeamRow[];
		onjoined?: (teamId: string) => void;
	} = $props();

	// On a phone a channel's switches stand under its name, which beside them would have no room
	const phone = new MediaQuery('max-width: 40rem', false);

	function place(d: ChatDestination): string {
		if (!teams) return d.workspace_name ?? '';
		return d.workspace_name
			? m.chat_channel_team_in({ team: d.team_name, workspace: d.workspace_name })
			: m.chat_channel_team_line({ team: d.team_name });
	}

	// A channel people outside the company can read hears nothing from Marmot until someone allows it
	const silent = (d: ChatDestination) => !!d.external && !d.external_confirmed;

	async function change(d: ChatDestination, next: Partial<ChatDestination>) {
		const set = (value: ChatDestination) =>
			(destinations = destinations.map((x) => (x.id === d.id ? value : x)));
		set({ ...d, ...next });
		try {
			await updateDestination(d, next);
		} catch (err) {
			set(d);
			toasts.error(chatErrorWords(err, m.chat_channel_save_error()));
		}
	}

	async function test(d: ChatDestination) {
		const channel = channelLabel(d.provider, d.channel_name);
		try {
			await sendTest(d);
			toasts.success(m.chat_test_sent({ channel }));
		} catch (err) {
			toasts.error(chatErrorWords(err, m.chat_test_error()));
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
			destinations = destinations.filter((x) => x.id !== d.id);
			toasts.success(m.chat_channel_removed({ channel }));
		} catch (err) {
			toasts.error(chatErrorWords(err, m.chat_channel_remove_error()));
		}
	}
</script>

<mm-list aria-label={m.chat_channels()}>
	{#each destinations as d (d.id)}
		{@const channel = channelLabel(d.provider, d.channel_name)}
		{@const nobody = d.answers ? empty.find((t) => t.id === d.team_id) : undefined}
		{#snippet switches()}
			<mm-switch
				label={m.chat_channel_answers_short()}
				checked={d.answers}
				onmm-change={(e: CustomEvent<MmSwitchDetail>) => change(d, { answers: e.detail.checked })}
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
				{#if place(d)}<span>{place(d)}</span>{/if}
				{#if silent(d)}
					<span>{m.chat_channel_external_silent()}</span>
					<span>
						<mm-button size="sm" onclick={() => change(d, { external_confirmed: true })}>
							{m.chat_channel_external_confirm()}
						</mm-button>
					</span>
				{:else if d.external}
					<span>{m.chat_channel_external()}</span>
				{/if}
				{#if d.events.length && d.include_results}
					<span>{m.chat_channel_results_on()}</span>
				{/if}
				{#if d.last_error}<span>{d.last_error}</span>{/if}
				{#if nobody}
					<EmptyTeamNote team={nobody} onjoined={() => onjoined?.(nobody.id)} />
				{/if}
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
						onmm-select={(e: CustomEvent<MenuSelectDetail>) => {
							if (e.detail.value === 'test') test(d);
							else if (e.detail.value === 'results')
								change(d, { include_results: !d.include_results });
							else remove(d);
						}}
					>
						<mm-menu-item value="test" icon="chat">{m.chat_test()}</mm-menu-item>
						{#if d.events.length}
							<mm-menu-item value="results" icon="article">
								{d.include_results ? m.chat_channel_results_hide() : m.chat_channel_results_show()}
							</mm-menu-item>
						{/if}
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
