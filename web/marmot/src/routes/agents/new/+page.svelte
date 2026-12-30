<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot, onAccessChange } from '#lib/iam/myAccess.ts';
	import { getAgentCapabilities } from '#lib/agents/api.ts';
	import type { AgentCapabilities } from '#lib/agents/api.ts';
	import { isSwitchedOff, modelGap } from '#lib/agents/models.ts';
	import AgentCreateFlow from '#components/agents/AgentCreateFlow.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';
	import NoModel from '#components/agents/NoModel.svelte';

	// A link can carry the words to start from, a ready-made agent, or a draft made in a chat
	const asked = page.url.searchParams.get('prompt') ?? '';
	const blueprint = page.url.searchParams.get('blueprint') ?? '';
	const draftId = page.url.searchParams.get('draft') ?? '';

	let capabilities = $state<AgentCapabilities | null>(null);
	let gap = $derived(modelGap(capabilities));
	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));
	let loadError = $state('');

	setCrumbs([
		{ label: m.agents_heading(), href: resolve('/agents') },
		{ label: m.agents_new_heading() }
	]);

	async function load() {
		loadError = '';
		try {
			capabilities = await getAgentCapabilities();
		} catch (err) {
			loadError = err instanceof Error ? err.message : m.agents_error_load();
		}
	}

	onMount(load);
	// Not once the form is there, which someone may be filling in
	onAccessChange(() => {
		if (!capabilities?.can?.create.allowed) load();
	});
</script>

<svelte:head>
	<title>{m.agents_new_page_title()}</title>
</svelte:head>

<div class="mm-stack">
	<mm-page-header heading={m.agents_new_heading()}></mm-page-header>
	{#if $myAccess.checked && !canView}
		<AgentsUnavailable reason="no-access" />
	{:else if loadError}
		<mm-callout tone="danger" heading={m.agents_error_load()}>
			{loadError}
			<mm-button slot="actions" size="sm" onclick={load}>{m.common_retry()}</mm-button>
		</mm-callout>
	{:else if !capabilities}
		<mm-skeleton loading count={6}></mm-skeleton>
	{:else if isSwitchedOff(capabilities)}
		<AgentsUnavailable reason="not-enabled" />
	{:else if !capabilities.can?.create.allowed}
		<AgentsUnavailable reason="no-change" why={capabilities.can?.create.reason} />
	{:else}
		{#if gap}<NoModel {gap} />{/if}
		<AgentCreateFlow
			{capabilities}
			preset={asked ? { prompt: asked } : {}}
			blueprintId={blueprint}
			{draftId}
		/>
	{/if}
</div>
