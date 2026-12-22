<script lang="ts">
	import { onMount } from 'svelte';
	import { html, nothing } from 'lit';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { rowMenu } from '#lib/users/cells.ts';
	import {
		listModels,
		deleteModel,
		testModel,
		getModelDefaults,
		setModelDefaults,
		type ModelConnection,
		type ModelDefaults,
		type ModelTestResult
	} from '#lib/models/api.ts';
	import ModelDialog from '#components/settings/models/ModelDialog.svelte';
	import ModelTestOutcome from '#components/settings/models/ModelTestOutcome.svelte';

	let canManage = $derived(holdsAtRoot($myAccess, 'models:manage'));

	let models = $state<ModelConnection[]>([]);
	let defaults = $state<ModelDefaults>({ chat_model_id: '', tasks_model_id: '' });
	let loading = $state(true);
	let error = $state('');
	let savingDefaults = $state(false);
	let dialog = $state<ModelDialog>();
	// The latest row test, shown under the table so its message and any warning can be read in full
	let rowTest = $state<{ name: string; result: ModelTestResult } | null>(null);
	let testingID = $state('');

	async function load() {
		loading = true;
		error = '';
		try {
			[models, defaults] = await Promise.all([
				listModels(m.models_list_error()),
				getModelDefaults(m.models_list_error())
			]);
		} catch (err) {
			error = err instanceof Error ? err.message : m.models_list_error();
		} finally {
			loading = false;
		}
	}

	onMount(load);

	function saved(conn: ModelConnection) {
		const exists = models.some((c) => c.id === conn.id);
		models = exists
			? models.map((c) => (c.id === conn.id ? conn : c))
			: [...models, conn].sort((a, b) => a.name.localeCompare(b.name));
		toasts.success(
			exists ? m.models_updated({ name: conn.name }) : m.models_created({ name: conn.name })
		);
	}

	async function runTest(conn: ModelConnection) {
		testingID = conn.id;
		rowTest = null;
		try {
			const result = await testModel(conn.id, m.models_test_error());
			rowTest = { name: conn.name, result };
			// The server records the outcome on the connection, so reload it to show the new last result
			models = await listModels(m.models_list_error());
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
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.models_delete_error());
		}
	}

	async function chooseDefault(key: keyof ModelDefaults, id: string) {
		const previous = defaults;
		defaults = { ...defaults, [key]: id };
		savingDefaults = true;
		try {
			defaults = await setModelDefaults(defaults, m.models_defaults_error());
			toasts.success(m.models_defaults_saved());
		} catch (err) {
			defaults = previous;
			toasts.error(err instanceof Error ? err.message : m.models_defaults_error());
		} finally {
			savingDefaults = false;
		}
	}

	function onRowMenu(conn: ModelConnection, value: string) {
		if (value === 'edit') dialog?.open(conn);
		else if (value === 'delete') remove(conn);
	}

	let columns = $derived<DataTableColumn<ModelConnection>[]>([
		{ key: 'name', header: m.common_name(), minWidth: 160 },
		{
			key: 'protocol',
			header: m.models_col_protocol(),
			width: 170,
			minWidth: 150,
			value: (c) =>
				c.protocol === 'anthropic' ? m.models_protocol_anthropic() : m.models_protocol_openai()
		},
		{ key: 'model', header: m.models_col_model(), type: 'mono', minWidth: 160 },
		{
			key: 'context_tokens',
			header: m.models_col_context(),
			width: 120,
			minWidth: 110,
			align: 'end',
			value: (c) => c.context_tokens.toLocaleString()
		},
		{
			key: 'last_test_at',
			header: m.models_col_last_test(),
			width: 150,
			minWidth: 130,
			value: (c) =>
				c.last_test_ok == null
					? ''
					: c.last_test_ok
						? m.models_test_passed()
						: m.models_test_failed(),
			render: (c) =>
				c.last_test_ok == null
					? html`<span class="mm-muted">${m.models_not_tested()}</span>`
					: c.last_test_ok
						? html`<span title=${c.last_test_message ?? ''}>${m.models_test_passed()}</span>`
						: html`<mm-status-pill status="danger" icon="error" title=${c.last_test_message ?? ''}
								>${m.models_test_failed()}</mm-status-pill
							>`
		},
		{
			key: 'actions',
			header: m.common_actions(),
			width: 230,
			minWidth: 200,
			align: 'end',
			render: (c) =>
				canManage
					? html`<span
							class="mm-cluster"
							style="--mm-gap:var(--space-1);justify-content:flex-end;flex-wrap:nowrap"
						>
							<mm-button
								size="sm"
								icon="play-arrow"
								?loading=${testingID === c.id}
								label=${m.models_test_named({ name: c.name })}
								@click=${() => runTest(c)}
								>${m.models_test_button()}</mm-button
							>
							${
								c.read_only
									? nothing
									: rowMenu(
											m.models_actions_for({ name: c.name }),
											[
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
							}
						</span>`
					: nothing
		}
	]);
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
		{#if canManage}
			<mm-button slot="actions" variant="primary" icon="add" onclick={() => dialog?.open(null)}>
				{m.models_add_button()}
			</mm-button>
		{/if}
	</mm-page-header>

	{#if $myAccess.checked && !canManage}
		<mm-callout tone="info" compact>{m.models_read_only()}</mm-callout>
	{/if}

	{#if !loading && !error && models.length === 0}
		<mm-empty-state heading={m.models_none_yet()} description={m.models_empty_hint()} seed={4}
		></mm-empty-state>
	{:else}
		<mm-data-table
			label={m.settings_models()}
			{columns}
			rows={models}
			row-key="id"
			loading={loading && models.length === 0}
			{error}
			onmm-retry={load}
		></mm-data-table>

		{#if rowTest}
			<mm-section heading={m.models_test_result_heading({ name: rowTest.name })}>
				<ModelTestOutcome result={rowTest.result} />
			</mm-section>
		{/if}

		{#if !loading && !error}
			<mm-section heading={m.models_defaults_heading()} description={m.models_defaults_intro()}>
				<div class="defaults">
					<mm-select
						label={m.models_default_chat_label()}
						help={m.models_default_chat_help()}
						value={defaults.chat_model_id}
						disabled={!canManage || savingDefaults}
						onmm-change={(e: CustomEvent<{ value: string }>) =>
							chooseDefault('chat_model_id', e.detail.value)}
					>
						<mm-option value="" label={m.models_default_none()}></mm-option>
						{#each models as c (c.id)}
							<mm-option value={c.id} label={c.name}></mm-option>
						{/each}
					</mm-select>
					<mm-select
						label={m.models_default_tasks_label()}
						help={m.models_default_tasks_help()}
						value={defaults.tasks_model_id}
						disabled={!canManage || savingDefaults}
						onmm-change={(e: CustomEvent<{ value: string }>) =>
							chooseDefault('tasks_model_id', e.detail.value)}
					>
						<mm-option value="" label={m.models_default_none()}></mm-option>
						{#each models as c (c.id)}
							<mm-option value={c.id} label={c.name}></mm-option>
						{/each}
					</mm-select>
				</div>
			</mm-section>
		{/if}
	{/if}
</div>

{#if canManage}
	<ModelDialog bind:this={dialog} onSaved={saved} />
{/if}

<style>
	.defaults {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr));
		gap: var(--space-5);
		max-inline-size: 48rem;
	}
</style>
