<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { settingsCrumbs } from '#lib/settings/sections.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { rowMenu } from '#lib/users/cells.ts';
	import { alertProviderName } from '#lib/agents/events.ts';
	import {
		deleteAlertSource,
		isAgentsNotEnabled,
		listAlertSources,
		rotateAlertSource
	} from '#lib/agents/api.ts';
	import type { AlertSource, AlertSourceSecret } from '#lib/agents/api.ts';
	import AddAlertSource from '#components/agents/AddAlertSource.svelte';
	import AgentsUnavailable from '#components/agents/AgentsUnavailable.svelte';

	// Where alerting systems and other apps send what agents start from. Only administrators open this page, which Settings itself sees to.
	let sources = $state<AlertSource[]>([]);
	let loading = $state(true);
	let error = $state('');
	let notEnabled = $state(false);
	let adding = $state(false);
	let asked = $state('');
	let replaced = $state<AlertSourceSecret | null>(null);

	setCrumbs(settingsCrumbs({ label: m.settings_alert_sources_label() }));

	async function load() {
		error = '';
		try {
			sources = await listAlertSources();
		} catch (err) {
			if (isAgentsNotEnabled(err)) notEnabled = true;
			else error = err instanceof Error ? err.message : m.alert_sources_error_load();
		} finally {
			loading = false;
		}
	}

	async function rotate(source: AlertSource) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.alert_sources_rotate_heading({ name: source.name }),
			body: m.alert_sources_rotate_body(),
			confirmLabel: m.alert_sources_rotate()
		});
		if (!ok) return;
		try {
			replaced = await rotateAlertSource(source.id);
			load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.alert_sources_error_rotate());
		}
	}

	async function remove(source: AlertSource) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.alert_sources_delete_heading({ name: source.name }),
			body: m.alert_sources_delete_body(),
			confirmLabel: m.alert_sources_delete(),
			confirmText: source.name
		});
		if (!ok) return;
		try {
			await deleteAlertSource(source.id);
			sources = sources.filter((s) => s.id !== source.id);
			toasts.success(m.alert_sources_deleted_toast({ name: source.name }));
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.alert_sources_error_delete());
		}
	}

	let columns = $derived<DataTableColumn<AlertSource>[]>([
		{ key: 'name', header: m.alert_sources_col_name(), minWidth: 140 },
		{
			key: 'provider',
			header: m.alert_sources_provider(),
			width: 140,
			minWidth: 120,
			value: (s) => alertProviderName(s.provider)
		},
		{ key: 'url', header: m.alert_sources_col_address(), minWidth: 160 },
		{
			key: 'rotated_at',
			header: m.alert_sources_col_changed(),
			type: 'date',
			width: 130,
			minWidth: 120
		},
		{
			key: 'actions',
			header: m.common_actions(),
			width: 80,
			minWidth: 80,
			align: 'end',
			render: (s) =>
				rowMenu(
					m.alert_sources_actions({ name: s.name }),
					[
						{ value: 'rotate', label: m.alert_sources_rotate(), icon: 'refresh' },
						{ value: 'delete', label: m.alert_sources_delete(), icon: 'delete', danger: true }
					],
					(value) => (value === 'rotate' ? rotate(s) : remove(s))
				)
		}
	]);

	onMount(() => {
		load();
		// A draft that needs an alert source links here with the system to add; the flag goes so a refresh does not reopen it
		const add = page.url.searchParams.get('add');
		if (add !== null) {
			asked = add;
			adding = true;
			goto(resolve('/settings/alert-sources'), { replace: true, reset: false });
		}
	});
</script>

<svelte:head>
	<title>{m.settings_alert_sources_label()} · {m.settings_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-5)">
	<mm-page-header
		heading={m.settings_alert_sources_label()}
		compact
		count={loading || error || notEnabled ? undefined : sources.length}
		description={m.settings_alert_sources_description()}
	>
		{#if sources.length}<mm-button
				slot="actions"
				variant="primary"
				icon="add"
				onclick={() => (adding = true)}
			>
				{m.alert_sources_add()}
			</mm-button>{/if}
	</mm-page-header>

	{#if notEnabled}
		<AgentsUnavailable reason="not-enabled" />
	{:else if !loading && !error && !sources.length}
		<mm-empty-state
			heading={m.alert_sources_empty_heading()}
			description={m.alert_sources_empty_body()}
			seed={4}
		>
			<mm-button slot="action" variant="primary" icon="add" onclick={() => (adding = true)}>
				{m.alert_sources_add()}
			</mm-button>
		</mm-empty-state>
	{:else}
		<mm-data-table
			label={m.settings_alert_sources_label()}
			{columns}
			rows={sources}
			loading={loading && !sources.length}
			{error}
			onmm-retry={load}
		></mm-data-table>
	{/if}
</div>

{#if adding || replaced}
	<AddAlertSource
		provider={asked}
		secret={replaced}
		onclose={() => {
			adding = false;
			replaced = null;
			asked = '';
		}}
		oncreated={load}
	/>
{/if}
