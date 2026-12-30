<script lang="ts">
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { Option } from '#lib/changes/api.ts';
	import ToolResultsNotice from '#components/assistant/ToolResultsNotice.svelte';
	import PrivateRepositories from '#components/runs/PrivateRepositories.svelte';

	interface Props {
		queryEnabled: boolean;
		ingestOnQuery: boolean;
		/** What somebody chose, or undefined for the default, which is on. */
		checkTables?: boolean;
		/** Whether Marmot can count what this source's tables hold. */
		checkable?: boolean;
		/** Whether it is on now, so that anyone who may edit the pipeline can switch it off. */
		counting?: boolean;
		/** Whether the source bills by what is read. */
		bills?: boolean;
		/** Whether Marmot looks for joins between its tables too. */
		joins?: boolean;
		/** Whether the source answers no queries and has tools that read, which this switches instead. */
		reads?: boolean;
		readLive?: boolean;
		/** Whether reading can be switched on, and why not, once the server has said. */
		canRead?: Option | null;
		/** The GitHub connection it signs in through, whose private repositories are chosen here. */
		connection?: string;
		privateRepositories?: number[];
	}

	let {
		queryEnabled = $bindable(false),
		ingestOnQuery = $bindable(false),
		checkTables = $bindable(),
		checkable = false,
		counting = true,
		bills = false,
		joins = false,
		reads = false,
		readLive = $bindable(false),
		canRead = null,
		connection = '',
		privateRepositories = $bindable([])
	}: Props = $props();

	const canManage = $derived(auth.hasPermission('access', 'manage'));
	let readSwitch = $state<HTMLElement>();
	let reading = $derived(readLive && !!canRead?.allowed);
	/** What the connection itself allows, which only GitHub and the server can say. */
	let connected = $state<Option | null>(null);
</script>

<!-- Querying is what people connect sources for, so it leads the pipeline's setup -->
<mm-panel
	id="query-access"
	heading={reads ? m.pipelines_live_heading() : m.pipelines_query_toggle_label()}
	icon="terminal"
	padding="default"
>
	<div class="mm-stack" style="--mm-gap: var(--space-4)">
		{#if !reads}
			<mm-switch
				label={m.pipelines_query_switch_label()}
				description={canManage
					? `${m.pipelines_query_toggle_hint()} ${m.pipelines_query_role_hint()}`
					: m.pipelines_query_no_permission()}
				checked={queryEnabled}
				disabled={!canManage}
				onmm-change={(e: CustomEvent<{ checked: boolean }>) => {
					queryEnabled = e.detail.checked;
					if (queryEnabled) ingestOnQuery = true;
				}}
			></mm-switch>
			{#if queryEnabled}
				<mm-switch
					label={m.pipelines_ingest_on_query_label()}
					description={m.pipelines_ingest_on_query_hint()}
					checked={ingestOnQuery}
					disabled={!canManage}
					onmm-change={(e: CustomEvent<{ checked: boolean }>) => (ingestOnQuery = e.detail.checked)}
				></mm-switch>
				{#if checkable}
					<mm-switch
						label={m.pipelines_check_tables_label()}
						description={bills
							? m.pipelines_check_tables_hint_bills()
							: joins
								? m.pipelines_check_tables_hint_joins()
								: m.pipelines_check_tables_hint()}
						checked={checkTables ?? true}
						disabled={!canManage && !counting}
						onmm-change={(e: CustomEvent<{ checked: boolean }>) => (checkTables = e.detail.checked)}
					></mm-switch>
				{/if}
			{/if}
		{:else}
			<!-- Made afresh when it may be used, since a switch that was disabled can stay disabled -->
			{#key canRead?.allowed}
				<mm-switch
					bind:this={readSwitch}
					label={m.pipelines_read_label()}
					description={canRead?.reason ?? m.pipelines_read_hint()}
					checked={reading}
					disabled={!canRead?.allowed}
					onmm-change={(e: CustomEvent<{ checked: boolean }>) => (readLive = e.detail.checked)}
				></mm-switch>
			{/key}
			{#if reading && connection}
				<PrivateRepositories
					{connection}
					bind:chosen={privateRepositories}
					bind:canRead={connected}
				/>
				{#if connected && !connected.allowed}
					<mm-callout tone="warning" compact>{connected.reason}</mm-callout>
				{/if}
			{/if}
			{#if reading}<ToolResultsNotice source returnTo={readSwitch} />{/if}
		{/if}
	</div>
</mm-panel>
