<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import { tick } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { ReportsTo } from '#lib/agents/api.ts';
	import { matchChannels, matchTeams, reportChannels } from '#lib/agents/channels.ts';
	import { reportsToName } from '#lib/agents/format.ts';
	import type { ChatDestination } from '#lib/chat/api.ts';
	import { channelLabel } from '#lib/chat/platforms.ts';
	import type { Owner } from '#lib/dataproducts/types.ts';
	import { myAccess } from '#lib/iam/myAccess.ts';
	import { userProfile } from '#lib/stores/user.ts';

	// Who is told when a run finishes: one person, one team or one channel a team chose, all found by name in one search. Left empty, it is whoever saves the agent.
	let { value = $bindable(), error = '' }: { value: ReportsTo | null; error?: string } = $props();

	type Combobox = HTMLElement & { value: string };
	let combobox = $state<Combobox | null>(null);
	// A lookup from option value back to what it stands for, and the channels asked for once, neither rendered
	const found: Record<string, ReportsTo> = {};
	let channels: Promise<ChatDestination[]> | undefined;

	function option(to: ReportsTo, shown: { label: string; description?: string; icon: string }) {
		const key = `${to.type}:${to.id}`;
		found[key] = to;
		return { value: key, ...shown };
	}

	async function owners(query: string, signal: AbortSignal): Promise<Owner[]> {
		if (query.trim().length < 2) return [];
		const res = await fetchApi(`/owners/search?q=${encodeURIComponent(query)}&limit=20`, {
			signal
		});
		// Someone who may not look up everyone still finds the teams they are in
		if (res.status === 403)
			return matchTeams((await userProfile.load())?.teams ?? [], query).map((t) => ({
				...t,
				type: 'team' as const
			}));
		if (!res.ok) throw new Error(res.statusText);
		return (await res.json()).owners ?? [];
	}

	async function loader(query: string, signal: AbortSignal) {
		channels ??= userProfile
			.load()
			.then((profile) => reportChannels(profile?.teams ?? [], $myAccess.admin));
		const [people, all] = await Promise.all([owners(query, signal), channels]);
		return [
			...people.map((o) => {
				const name = o.name || o.username || o.id;
				return option(
					{ type: o.type, id: o.id, name },
					{
						label: name,
						description: o.type === 'user' ? o.email || o.username : undefined,
						icon: o.type === 'team' ? 'groups' : 'person'
					}
				);
			}),
			...matchChannels(all, query).map((d) =>
				option(
					{ type: 'channel', id: d.id, name: d.channel_name, provider: d.provider },
					{
						label: channelLabel(d.provider, d.channel_name),
						description: d.workspace_name
							? m.agents_reports_channel_in({ team: d.team_name, workspace: d.workspace_name })
							: m.agents_reports_channel({ team: d.team_name }),
						icon: 'chat'
					}
				)
			)
		];
	}

	async function choose(event: CustomEvent<{ value: string }>) {
		const to = found[event.detail.value];
		if (!to) return;
		// The last one picked replaces the one before it
		value = to;
		await tick();
		if (combobox) combobox.value = '';
	}

	function clear() {
		value = null;
		combobox?.focus();
	}
</script>

<div class="mm-stack" style="--mm-gap: var(--space-2)">
	<mm-combobox
		bind:this={combobox}
		label={m.agents_reports_label()}
		help={m.agents_reports_help()}
		{error}
		placeholder={m.agents_reports_placeholder()}
		{loader}
		onmm-change={choose}
	></mm-combobox>
	{#if value}
		<div>
			{#if value.type === 'channel'}
				<mm-tag removable onmm-remove={clear}>{reportsToName(value)}</mm-tag>
			{:else}
				<mm-owner-chip
					name={reportsToName(value)}
					kind={value.type === 'team' ? 'team' : 'person'}
					removable
					onmm-remove={clear}
				></mm-owner-chip>
			{/if}
		</div>
	{/if}
	{#if value?.type === 'channel'}
		<mm-callout
			tone="info"
			icon="visibility"
			heading={m.agents_reports_audience({ channel: reportsToName(value) })}
		>
			{m.agents_reports_sensitive()}
		</mm-callout>
	{/if}
</div>
