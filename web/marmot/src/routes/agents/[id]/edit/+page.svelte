<script lang="ts">
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot, onAccessChange } from '#lib/iam/myAccess.ts';
	import { modelGap } from '#lib/agents/models.ts';
	import { getAgent, getAgentCapabilities, isAgentsNotEnabled } from '#lib/agents/api.ts';
	import type { Agent, AgentCapabilities } from '#lib/agents/api.ts';
	import AgentEditor from '#components/agents/AgentEditor.svelte';
	import NoModel from '#components/agents/NoModel.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';

	let canView = $derived(holdsAtRoot($myAccess, 'tasks:view'));

	let agentId = $derived(page.params.id ?? '');
	let agent = $state<Agent | null>(null);
	let capabilities = $state<AgentCapabilities | null>(null);
	let notEnabled = $state(false);
	let loadError = $state('');

	let detailHref = $derived(resolve('/agents/[id]', { id: agentId }));
	let gap = $derived(modelGap(capabilities));
	let agentName = $derived(agent?.name ?? m.agents_fallback_name());

	async function load(id: string) {
		agent = null;
		loadError = '';
		notEnabled = false;
		try {
			const [caps, loaded] = await Promise.all([getAgentCapabilities(), getAgent(id)]);
			if (id !== agentId) return;
			capabilities = caps;
			agent = loaded;
		} catch (err) {
			if (isAgentsNotEnabled(err)) notEnabled = true;
			else loadError = err instanceof Error ? err.message : m.agents_error_load();
		}
	}

	$effect(() => {
		load(agentId);
	});
	// Not once the form is there, which someone may be filling in
	onAccessChange(() => {
		if (!agent?.can.change.allowed) load(agentId);
	});

	$effect(() => {
		setCrumbs([
			{ label: m.agents_heading(), href: resolve('/agents') },
			{ label: agentName, href: detailHref },
			{ label: m.common_edit() }
		]);
	});
</script>

<svelte:head>
	<title>{m.agents_edit_page_title({ name: agentName })}</title>
</svelte:head>

<div class="mm-stack">
	<mm-page-header heading={m.agents_edit_heading()}></mm-page-header>
	{#if $myAccess.checked && !canView}
		<AgentsUnavailable reason="no-access" />
	{:else if notEnabled}
		<AgentsUnavailable reason="not-enabled" />
	{:else if loadError}
		<mm-callout tone="danger" heading={m.agents_error_load()}>
			{loadError}
			<mm-button slot="actions" size="sm" href={resolve('/agents')}>
				{m.agents_back_to_agents()}
			</mm-button>
		</mm-callout>
	{:else if !agent}
		<mm-skeleton loading count={6}></mm-skeleton>
	{:else if !agent.can.change.allowed}
		<AgentsUnavailable reason="no-change" why={agent.can.change.reason} />
	{:else}
		{#if gap}<NoModel {gap} />{/if}
		{#key agent.id}
			<AgentEditor
				{agent}
				{capabilities}
				cancelHref={detailHref}
				toLimit={page.url.searchParams.has('limit')}
			/>
		{/key}
	{/if}
</div>
