<script lang="ts">
	import '@marmotdata/elements/button.js';
	import '@marmotdata/elements/search-field.js';
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { fetchApi } from '#lib/api.ts';
	import { pluginLogo } from '#lib/plugins/logo.ts';
	import { m } from '#lib/paraglide/messages.js';
	import FoundSources from '#components/runs/FoundSources.svelte';

	// Leads with what Marmot found on its own, and without that with an address to paste. Either opens the form for a new pipeline.
	interface Props {
		failed?: { id: string; name: string } | null;
		found: boolean;
	}
	let { failed = null, found }: Props = $props();

	interface Plugin {
		id: string;
		name: string;
		icon?: string;
	}

	const SHOWN = 5;
	// To begin with where nothing was found. Not everybody has a warehouse or code, so documents and tickets stand beside data
	const COMMON = ['atlassian', 'github', 'googledrive', 'notion', 'postgresql', 'snowflake'];

	let plugins = $state<Plugin[]>([]);
	let search = $state('');
	let count = $state(0);
	// Whoever has begun to type keeps the field, whatever is found meanwhile
	let typing = $state(false);
	let leads = $derived((found || count > 0) && !typing);
	let matches = $derived.by(() => {
		const q = search.trim().toLowerCase();
		if (!q) return [];
		return plugins
			.filter((p) => p.name.toLowerCase().includes(q) || p.id.toLowerCase().includes(q))
			.sort((a, b) => a.name.localeCompare(b.name))
			.slice(0, SHOWN);
	});
	let common = $derived(
		leads || search.trim() ? [] : COMMON.flatMap((id) => plugins.find((p) => p.id === id) ?? [])
	);

	onMount(async () => {
		try {
			const res = await fetchApi('/plugins');
			if (res.ok) plugins = (await res.json()).plugins ?? [];
		} catch {
			// The page with all sources says what is wrong
		}
	});
</script>

<p>{m.home_step_source_body()}</p>
{#if failed}
	<mm-callout tone="danger" compact heading={m.home_step_source_failed({ name: failed.name })}>
		<mm-button slot="actions" size="sm" href={resolve('/runs/[id]', { id: failed.id })}>
			{m.home_step_source_failed_open()}
		</mm-button>
	</mm-callout>
{/if}
{#if !leads}
	<mm-search-field
		label={m.home_step_source_search()}
		hide-label
		placeholder={m.home_step_source_search()}
		value={search}
		style="inline-size: 100%"
		onfocusin={() => (typing = true)}
		oninput={(e: Event) => (search = (e.currentTarget as HTMLInputElement).value)}
	></mm-search-field>
{/if}
<FoundSources {search} allows={(id) => plugins.some((p) => p.id === id)} menu={false} bind:count />
{#if common.length > 0}
	<div class="common" role="group" aria-label={m.home_step_source_common()}>
		{#each common as p (p.id)}
			<mm-button size="sm" href="{resolve('/pipelines/new')}?plugin={encodeURIComponent(p.id)}">
				<mm-provider-logo slot="icon" provider={pluginLogo(p.id, p.icon)} size="16" decorative
				></mm-provider-logo>
				{p.name}
			</mm-button>
		{/each}
	</div>
{/if}
{#if matches.length > 0}
	<mm-list aria-label={m.home_step_source_title()}>
		{#each matches as p (p.id)}
			<mm-list-item href="{resolve('/pipelines/new')}?plugin={encodeURIComponent(p.id)}">
				<mm-provider-logo slot="start" provider={pluginLogo(p.id, p.icon)} size="20" decorative
				></mm-provider-logo>
				{p.name}
			</mm-list-item>
		{/each}
	</mm-list>
{/if}
<div>
	<mm-link href={resolve('/pipelines/new')}>
		{leads ? m.home_step_source_other() : m.home_step_source_all()}
	</mm-link>
</div>

<style>
	.common {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	p {
		margin: calc(-1 * var(--space-2)) 0 0;
		font: var(--text-dense);
		color: var(--mm-text-2);
	}
</style>
