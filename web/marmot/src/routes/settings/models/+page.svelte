<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { html, nothing } from 'lit';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { rowMenu } from '#lib/users/cells.ts';
	import {
		listModels,
		deleteModel,
		getModelUsage,
		getSensitiveData,
		testModel,
		getModelDefaults,
		setModelDefaults,
		type ModelConnection,
		type ModelDefaults,
		type ModelTestResult,
		type ModelUsage as Usage,
		type SensitiveDataState
	} from '#lib/models/api.ts';
	import { locationName } from '#lib/models/location.ts';
	import { awaitsChoice } from '#lib/models/sensitive.ts';
	import { costWords, lastMonths, tokenWords } from '#lib/models/usage.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import ModelUsage from '#components/settings/models/ModelUsage.svelte';
	import SensitiveData from '#components/settings/models/SensitiveData.svelte';
	import ModelDialog from '#components/settings/models/ModelDialog.svelte';
	import ConfiguredModelDialog from '#components/settings/models/ConfiguredModelDialog.svelte';
	import ModelTestOutcome from '#components/settings/models/ModelTestOutcome.svelte';

	let canManage = $derived(holdsAtRoot($myAccess, 'models:manage'));

	let models = $state<ModelConnection[]>([]);
	// Only the server's configuration may add models, so this page shows them and offers no change to them
	let managed = $state(false);
	let canEdit = $derived(canManage && !managed);
	let defaults = $state<ModelDefaults>({ chat_model_id: '', tasks_model_id: '' });
	let rule = $state<SensitiveDataState | null>(null);
	let usage = $state<Usage | null>(null);
	let usageRead = $state(false);
	let sensitive = $state<SensitiveData>();
	let loading = $state(true);
	let error = $state('');
	let dialog = $state<ModelDialog>();
	let configDialog = $state<ConfiguredModelDialog>();
	// The latest row test, shown under the table so its message and any warning can be read in full
	let rowTest = $state<{ name: string; result: ModelTestResult } | null>(null);
	let testShown = $state<HTMLElement>();
	let testingID = $state('');

	async function load() {
		loading = true;
		error = '';
		try {
			[{ models, managed }, defaults, rule] = await Promise.all([
				listModels(m.models_list_error()),
				getModelDefaults(m.models_list_error()),
				getSensitiveData(m.models_list_error())
			]);
		} catch (err) {
			error = err instanceof Error ? err.message : m.models_list_error();
		} finally {
			loading = false;
		}
	}

	// What was used says nothing about what is connected, so the page does without it when it cannot be read
	async function loadUsage() {
		try {
			usage = await getModelUsage(lastMonths(1)[0], m.models_usage_error());
		} catch {
			usage = null;
		} finally {
			usageRead = true;
		}
	}

	onMount(() => {
		void load();
		void loadUsage();
	});

	// A change to one model can change which one answers and whether a name is shared, which the server decides
	async function refresh() {
		try {
			[{ models, managed }, defaults, rule] = await Promise.all([
				listModels(m.models_list_error()),
				getModelDefaults(m.models_list_error()),
				getSensitiveData(m.models_list_error())
			]);
			void loadUsage();
		} catch {
			// The change was made, and the page is right again on the next load
		}
		// An open Ask Marmot panel answers with the new choice
		void assistant.refresh();
	}

	const nameOf = (id: string | undefined) => models.find((c) => c.id === id)?.name ?? '';

	// The line under a default: where it is set, or which model answers while none is chosen
	function defaultHelp(
		fromConfig: boolean | undefined,
		setting: string,
		chosen: string,
		inUse: string | undefined,
		help: string
	): string {
		if (fromConfig) return m.models_default_from_config({ setting });
		if (!chosen && inUse) return m.models_default_only_model({ name: nameOf(inUse) });
		return help;
	}

	function defaultError(removed: boolean | undefined, inUse: string | undefined): string {
		if (removed) return m.models_default_removed();
		return inUse ? '' : m.models_default_needed();
	}

	const optionLabel = (c: ModelConnection) =>
		c.name_conflict ? m.models_name_added_here({ name: c.name }) : c.name;

	let conflicts = $derived(models.filter((c) => c.name_conflict));

	function saved(conn: ModelConnection) {
		const exists = models.some((c) => c.id === conn.id);
		models = exists
			? models.map((c) => (c.id === conn.id ? conn : c))
			: [...models, conn].sort((a, b) => a.name.localeCompare(b.name));
		const done = exists
			? m.models_updated({ name: conn.name })
			: m.models_created({ name: conn.name });
		rowTest = null;
		// The server keeps the outcome of a test of these very settings, so only what was never tried is tried now. The connection is saved either way: its server may only be off at the moment
		if (conn.last_test_ok) toasts.success(done);
		else if (conn.last_test_ok === false) {
			toasts.warning(m.models_saved_not_working({ saved: done }));
			rowTest = {
				name: conn.name,
				result: { ok: false, message: conn.last_test_message ?? '', latency_ms: 0 }
			};
		} else {
			toasts.info(m.models_saved_testing({ saved: done }));
			void refresh().then(() => runTest(conn, true));
			return;
		}
		void refresh();
	}

	async function runTest(conn: ModelConnection, afterSave = false) {
		testingID = conn.id;
		rowTest = null;
		try {
			const result = await testModel(conn.id, m.models_test_error());
			rowTest = { name: conn.name, result };
			void tick().then(() => testShown?.scrollIntoView({ block: 'nearest' }));
			if (afterSave && result.ok) toasts.success(m.models_saved_works({ name: conn.name }));
			else if (afterSave) toasts.warning(m.models_saved_no_answer({ name: conn.name }));
			// The server records the outcome on the connection, so reload it to show the new last result
			({ models, managed } = await listModels(m.models_list_error()));
			void loadUsage();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.models_test_error());
		} finally {
			testingID = '';
		}
	}

	async function remove(conn: ModelConnection) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.models_delete_heading({ name: conn.name }),
			body: m.models_delete_body(),
			confirmLabel: m.models_delete_button(),
			confirmIcon: 'delete',
			tone: 'danger'
		});
		if (!ok) return;
		try {
			await deleteModel(conn.id, m.models_delete_error());
			models = models.filter((c) => c.id !== conn.id);
			if (defaults.chat_model_id === conn.id) defaults = { ...defaults, chat_model_id: '' };
			if (defaults.tasks_model_id === conn.id) defaults = { ...defaults, tasks_model_id: '' };
			toasts.success(m.models_deleted({ name: conn.name }));
			refresh();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.models_delete_error());
		}
	}

	// The choices stay open while one is saved: each save sends both, so the last one stands
	async function chooseDefault(key: 'chat_model_id' | 'tasks_model_id', id: string) {
		const previous = defaults;
		defaults = { ...defaults, [key]: id };
		try {
			defaults = await setModelDefaults(defaults, m.models_defaults_error());
			toasts.success(m.models_defaults_saved());
			void assistant.refresh();
		} catch (err) {
			defaults = previous;
			toasts.error(err instanceof Error ? err.message : m.models_defaults_error());
		}
	}

	function onRowMenu(conn: ModelConnection, value: string) {
		if (value === 'view') configDialog?.open(conn);
		else if (value === 'edit') dialog?.open(conn);
		else if (value === 'delete') remove(conn);
	}

	const tested = (c: ModelConnection) =>
		c.last_test_ok == null
			? html`<span class="mm-muted">${m.models_not_tested()}</span>`
			: c.last_test_ok
				? html`<span title=${c.last_test_message ?? ''}>${m.models_test_passed()}</span>`
				: html`<mm-status-pill status="danger" icon="error" title=${c.last_test_message ?? ''}
						>${m.models_test_failed()}</mm-status-pill
					>`;

	const runsWhere = (c: ModelConnection) => locationName(c.location) || m.models_location_unknown();

	function usedBy(c: ModelConnection, defaults: ModelDefaults): string[] {
		const chat = c.id === (defaults.chat_model_id || defaults.chat_in_use_id);
		const agents = c.id === (defaults.tasks_model_id || defaults.tasks_in_use_id);
		const count = c.agent_count ?? 0;
		return [
			chat && agents
				? m.models_default_for_both()
				: chat
					? m.models_default_for_chat()
					: agents
						? m.models_default_for_agents()
						: '',
			count ? m.models_agents_count({ count, formatted: formatNumber(count) }) : ''
		].filter(Boolean);
	}

	const lines = (first: string, second: string) =>
		html`<span style="display:flex;flex-direction:column;gap:var(--space-1)"
			><span>${first}</span>${
				second ? html`<span class="mm-caption">${second}</span>` : nothing
			}</span
		>`;

	function month(c: ModelConnection, usage: Usage | null) {
		if (!usage) return '';
		const used = usage.connections.find((u) => u.connection_id === c.id);
		return used?.calls
			? lines(costWords(used), tokenWords(used))
			: html`<span class="mm-muted">${m.models_usage_none_yet()}</span>`;
	}

	// On a phone the model and how its test went stand under its name, so the button that tests it is on screen too
	const phone = new MediaQuery('max-width: 40rem', false);
	const stacked = (c: ModelConnection) =>
		html`<span
			style="display:flex;flex-direction:column;align-items:flex-start;gap:var(--space-1);max-inline-size:100%"
			><span>${c.name}</span>${
				c.read_only
					? html`<span class="mm-caption">${m.models_from_config()}</span>`
					: c.name_conflict
						? html`<mm-status-pill status="warning" icon="warning"
								>${m.models_name_conflict()}</mm-status-pill
							>`
						: nothing
			}<mm-text variant="caption" tone="secondary" truncate style="max-inline-size:100%"
				>${c.model}</mm-text
			><span class="mm-caption">${runsWhere(c)}</span
			>${usedBy(c, defaults).length ? html`<span class="mm-caption">${usedBy(c, defaults).join(' · ')}</span>` : nothing}<span
				class="mm-dense"
				>${tested(c)}</span
			></span
		>`;

	// The least widths together fit the page at 1280px with the assistant closed
	let allColumns = $derived.by<DataTableColumn<ModelConnection>[]>(() => {
		// The table draws its cells again only for new columns, so what they show besides the row is read here
		const [chosen, used] = [defaults, usage];
		return [
			{
				key: 'name',
				header: m.common_name(),
				minWidth: 112,
				render: (c) =>
					c.read_only || c.name_conflict
						? html`<span
								style="display:inline-flex;flex-direction:column;align-items:flex-start;gap:var(--space-1)"
								><span>${c.name}</span>${
									c.read_only
										? html`<span class="mm-caption">${m.models_from_config()}</span>`
										: html`<mm-status-pill status="warning" icon="warning"
												>${m.models_name_conflict()}</mm-status-pill
											>`
								}</span
							>`
						: c.name
			},
			{
				key: 'model',
				header: m.models_col_model(),
				minWidth: 136,
				render: (c) =>
					html`<span
						style="display:flex;flex-direction:column;align-items:flex-start;gap:var(--space-1);max-inline-size:100%"
						><mm-text variant="mono" truncate title=${c.model} style="max-inline-size:100%"
							>${c.model}</mm-text
						><span class="mm-caption">${runsWhere(c)}</span></span
					>`
			},
			{
				key: 'agent_count',
				header: m.models_col_used_by(),
				minWidth: 116,
				value: (c) => usedBy(c, chosen).join(', '),
				render: (c) => {
					const [first, second = ''] = usedBy(c, chosen);
					return first ? lines(first, second) : '';
				}
			},
			{
				key: 'month',
				header: m.models_col_month(),
				minWidth: 116,
				value: (c) => used?.connections.find((u) => u.connection_id === c.id)?.cost_usd ?? 0,
				render: (c) => month(c, used)
			},
			{
				key: 'last_test_at',
				header: m.models_col_last_test(),
				width: 96,
				minWidth: 96,
				value: (c) =>
					c.last_test_ok == null
						? ''
						: c.last_test_ok
							? m.models_test_passed()
							: m.models_test_failed(),
				render: tested
			},
			{
				key: 'actions',
				header: m.common_actions(),
				width: 132,
				minWidth: 132,
				align: 'end',
				render: (c) =>
					canManage || c.read_only
						? html`<span
								style="display:flex;align-items:center;gap:var(--space-1);justify-content:flex-end"
							>
								${
									canManage
										? html`<mm-button
												size="sm"
												icon="play-arrow"
												?loading=${testingID === c.id}
												label=${m.models_test_named({ name: c.name })}
												@click=${() => runTest(c)}
												>${m.models_test_row_button()}</mm-button
											>`
										: nothing
								}
								${
									canEdit || c.read_only
										? rowMenu(
												m.models_actions_for({ name: c.name }),
												c.read_only
													? [{ value: 'view', label: m.models_view_button(), icon: 'visibility' }]
													: [
															{ value: 'edit', label: m.models_edit_button(), icon: 'edit' },
															{
																value: 'delete',
																label: m.models_delete_button(),
																icon: 'delete',
																danger: true
															}
														],
												(value) => onRowMenu(c, value)
											)
										: nothing
								}
							</span>`
						: nothing
			}
		];
	});
	let columns = $derived(
		phone.current
			? allColumns
					.filter((c) => c.key === 'name' || c.key === 'actions')
					.map((c) => (c.key === 'name' ? { ...c, render: stacked } : c))
			: allColumns
	);
	let marked = $derived(models.some((c) => c.read_only || c.name_conflict));
</script>

<svelte:head>
	<title>{m.settings_models()} · {m.settings_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-6)">
	<mm-page-header
		heading={m.settings_models()}
		compact
		count={loading || error ? undefined : models.length}
		description={m.models_page_description()}
	>
		{#if canEdit}
			<mm-button slot="actions" variant="primary" icon="add" onclick={() => dialog?.open(null)}>
				{m.models_add_button()}
			</mm-button>
		{/if}
	</mm-page-header>

	{#if managed}
		<mm-callout tone="info" compact>{m.models_managed()}</mm-callout>
	{:else if $myAccess.checked && !canManage}
		<mm-callout tone="info" compact>{m.models_read_only()}</mm-callout>
	{/if}

	{#if canManage && rule && awaitsChoice(rule)}
		<mm-callout tone="warning" heading={m.models_sensitive_banner_heading()}>
			{m.models_sensitive_banner_body()}
			<mm-button slot="actions" size="sm" onclick={() => sensitive?.reveal()}>
				{m.models_sensitive_banner_choose()}
			</mm-button>
			<mm-button slot="actions" size="sm" variant="secondary" onclick={() => sensitive?.save({})}>
				{m.models_sensitive_banner_keep()}
			</mm-button>
		</mm-callout>
	{/if}

	{#each conflicts as c (c.id)}
		<mm-callout tone="warning" compact>
			{m.models_name_conflict_detail({ name: c.name })}
		</mm-callout>
	{/each}

	{#if !loading && !error && models.length === 0}
		<mm-empty-state
			heading={m.models_none_yet()}
			description={managed ? m.models_managed_empty_hint() : m.models_empty_hint()}
			seed={4}
		></mm-empty-state>
	{:else}
		<mm-data-table
			style:--mm-row={phone.current ? (marked ? '160px' : '136px') : '60px'}
			label={m.settings_models()}
			{columns}
			rows={models}
			row-key="id"
			loading={loading && models.length === 0}
			{error}
			onmm-retry={load}
		></mm-data-table>

		{#if rowTest}
			<mm-section
				bind:this={testShown}
				heading={m.models_test_result_heading({ name: rowTest.name })}
			>
				<ModelTestOutcome result={rowTest.result} />
			</mm-section>
		{/if}

		{#if !loading && !error}
			<mm-section heading={m.models_defaults_heading()} description={m.models_defaults_intro()}>
				<div class="defaults">
					<mm-select
						label={m.models_default_chat_label()}
						help={defaultHelp(
							defaults.chat_from_config,
							'models.defaults.chat',
							defaults.chat_model_id,
							defaults.chat_in_use_id,
							m.models_default_chat_help()
						)}
						value={defaults.chat_model_id}
						error={defaultError(defaults.chat_removed, defaults.chat_in_use_id)}
						disabled={!canManage || !!defaults.chat_from_config}
						onmm-change={(e: CustomEvent<{ value: string }>) =>
							chooseDefault('chat_model_id', e.detail.value)}
					>
						<mm-option value="" label={m.models_default_none()}></mm-option>
						{#each models as c (c.id)}
							<mm-option value={c.id} label={optionLabel(c)}></mm-option>
						{/each}
					</mm-select>
					<mm-select
						label={m.models_default_tasks_label()}
						help={defaultHelp(
							defaults.tasks_from_config,
							'models.defaults.agents',
							defaults.tasks_model_id,
							defaults.tasks_in_use_id,
							m.models_default_tasks_help()
						)}
						value={defaults.tasks_model_id}
						error={defaultError(defaults.tasks_removed, defaults.tasks_in_use_id)}
						disabled={!canManage || !!defaults.tasks_from_config}
						onmm-change={(e: CustomEvent<{ value: string }>) =>
							chooseDefault('tasks_model_id', e.detail.value)}
					>
						<mm-option value="" label={m.models_default_none()}></mm-option>
						{#each models as c (c.id)}
							<mm-option value={c.id} label={optionLabel(c)}></mm-option>
						{/each}
					</mm-select>
				</div>
			</mm-section>
			{#if rule}
				<SensitiveData bind:this={sensitive} bind:rule {models} {canManage} />
			{/if}
			{#if usageRead}
				<ModelUsage current={usage} />
			{/if}
		{/if}
	{/if}
</div>

<ConfiguredModelDialog bind:this={configDialog} {canManage} onTested={refresh} />
{#if canEdit}
	<ModelDialog bind:this={dialog} {models} allowed={rule?.allowed} onSaved={saved} />
{/if}

<style>
	.defaults {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr));
		gap: var(--space-5);
		max-inline-size: 48rem;
	}
</style>
