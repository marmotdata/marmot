<script lang="ts">
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		deleteAgent,
		getAgent,
		getAgentCapabilities,
		isAgentsNotEnabled
	} from '#lib/agents/api.ts';
	import type { AgentDraft } from '#lib/agents/draft.ts';
	import type { Agent, AgentCapabilities } from '#lib/agents/api.ts';
	import AgentEditor from '#components/agents/AgentEditor.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';

	let canManage = $derived(holdsAtRoot($myAccess, 'tasks:manage'));

	let agentId = $derived(page.params.id ?? '');
	let agent = $state<Agent | null>(null);
	let capabilities = $state<AgentCapabilities | null>(null);
	let notEnabled = $state(false);
	let loadError = $state('');

	let detailHref = $derived(resolve('/agents/[id]', { id: agentId }));
	// "Repeat on a schedule" on a one-off agent's page opens the editor with a schedule chosen, through the navigation's state or, from a link, ?repeat=schedule
	const preset: Partial<AgentDraft> =
		page.state.repeat || page.url.searchParams.get('repeat') === 'schedule'
			? { when: 'schedule', scheduleKind: 'repeat' }
			: {};
	let agentName = $derived(agent?.name ?? m.agents_fallback_name());

	async function load(id: string) {
		agent = null;
		loadError = '';
		notEnabled = false;
		try {
			const caps = await getAgentCapabilities();
			if (!caps.enabled && caps.reason !== 'no_model') {
				notEnabled = true;
				return;
			}
			const loaded = await getAgent(id);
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

	// Deleting is offered here as well as on the agent's page: an agent that needs a look is opened straight into its editor from the list, and may be one to get rid of rather than fix
	async function remove() {
		if (!agent) return;
		const ok = await MmConfirmDialog.confirm({
			heading: m.agents_delete_heading({ name: agent.name }),
			body: m.agents_delete_body(),
			confirmLabel: m.agents_delete_button(),
			confirmText: 'delete'
		});
		if (!ok) return;
		try {
			await deleteAgent(agent.id);
			toasts.success(m.agents_deleted_toast({ name: agent.name }));
			goto(resolve('/agents'));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.agents_error_delete());
		}
	}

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
	<mm-page-header heading={m.agents_edit_heading()} back-href={detailHref} back-label={agentName}>
		{#if agent && canManage}
			<mm-button slot="actions" variant="ghost" icon="delete" onclick={remove}>
				{m.agents_delete_button()}
			</mm-button>
		{/if}
	</mm-page-header>
	{#if $myAccess.checked && !canManage}
		<AgentsUnavailable reason="no-manage" />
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
	{:else}
		{#key agent.id}
			<AgentEditor {agent} {capabilities} {preset} cancelHref={detailHref} />
		{/key}
	{/if}
</div>
