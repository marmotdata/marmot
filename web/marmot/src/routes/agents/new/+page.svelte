<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { getAgentCapabilities } from '#lib/agents/api.ts';
	import type { AgentCapabilities } from '#lib/agents/api.ts';
	import { loadModels, modelGap, noModels } from '#lib/agents/models.ts';
	import AgentCreateFlow from '#components/agents/AgentCreateFlow.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';
	import NoModel from '#components/agents/NoModel.svelte';

	let canManage = $derived(holdsAtRoot($myAccess, 'tasks:manage'));

	// A link can carry the words to start from, and a starter on the Agents page names a ready-made agent, which fills every step it can
	const asked = page.url.searchParams.get('prompt') ?? '';
	const blueprint = page.url.searchParams.get('blueprint') ?? '';

	let capabilities = $state<AgentCapabilities | null>(null);
	let models = $state(noModels);
	let gap = $derived(modelGap(models, capabilities?.reason));
	let loadError = $state('');

	setCrumbs([
		{ label: m.agents_heading(), href: resolve('/agents') },
		{ label: m.agents_new_heading() }
	]);

	async function load() {
		loadError = '';
		try {
			const [caps, found] = await Promise.all([getAgentCapabilities(), loadModels()]);
			models = found;
			capabilities = caps;
		} catch (err) {
			loadError = err instanceof Error ? err.message : m.agents_error_load();
		}
	}

	onMount(load);
</script>

<svelte:head>
	<title>{m.agents_new_page_title()}</title>
</svelte:head>

<div class="mm-stack">
	<mm-page-header
		heading={m.agents_new_heading()}
		back-href={resolve('/agents')}
		back-label={m.agents_heading()}
	></mm-page-header>
	{#if $myAccess.checked && !canManage}
		<AgentsUnavailable reason="no-manage" />
	{:else if loadError}
		<mm-callout tone="danger" heading={m.agents_error_load()}>
			{loadError}
			<mm-button slot="actions" size="sm" onclick={load}>{m.common_retry()}</mm-button>
		</mm-callout>
	{:else if !capabilities}
		<mm-skeleton loading count={6}></mm-skeleton>
	{:else if gap === 'none'}
		<NoModel {gap} />
	{:else if !capabilities.enabled && !gap}
		<AgentsUnavailable reason="not-enabled" />
	{:else}
		{#if gap}
			<!-- An agent can still name one of the connected models itself -->
			<NoModel {gap} callout />
		{/if}
		<AgentCreateFlow
			{capabilities}
			preset={asked ? { prompt: asked } : {}}
			blueprintId={blueprint}
			cancelHref={resolve('/agents')}
		/>
	{/if}
</div>
