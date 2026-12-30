<script lang="ts">
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { Option } from '#lib/changes/api.ts';
	import ToolResultsNotice from '#components/assistant/ToolResultsNotice.svelte';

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
		/** Whether the source answers queries. */
		queryable?: boolean;
		/** What the plugin's tools can read, by title. Empty leaves reading out. */
		reads?: string[];
		readLive?: boolean;
		/** Whether reading can be switched on, and why not, once the server has said. */
		canRead?: Option | null;
	}

	let {
		queryEnabled = $bindable(false),
		ingestOnQuery = $bindable(false),
		checkTables = $bindable(),
		checkable = false,
		counting = true,
		bills = false,
		joins = false,
		queryable = true,
		reads = [],
		readLive = $bindable(false),
		canRead = null
	}: Props = $props();

	const canManage = $derived(auth.hasPermission('access', 'manage'));
	let reading = $derived(readLive && !!canRead?.allowed);
</script>

<!-- Querying is what people connect sources for, so it leads the pipeline's setup -->
<mm-panel
	id="query-access"
	heading={reads.length ? m.pipelines_live_heading() : m.pipelines_query_toggle_label()}
	icon="terminal"
	padding="default"
>
	<div class="mm-stack" style="--mm-gap: var(--space-4)">
		{#if queryable}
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
		{/if}
		{#if reads.length}
			<!-- Made afresh when it may be used, since a switch that was disabled can stay disabled -->
			{#key canRead?.allowed}
				<mm-switch
					label={m.pipelines_read_label()}
					description={canRead?.reason ??
						m.pipelines_read_hint_tools({
							tools: reads.join(', '),
							hint: m.pipelines_read_hint()
						})}
					checked={reading}
					disabled={!canRead?.allowed}
					onmm-change={(e: CustomEvent<{ checked: boolean }>) => (readLive = e.detail.checked)}
				></mm-switch>
			{/key}
			{#if reading}<ToolResultsNotice />{/if}
		{/if}
	</div>
</mm-panel>
