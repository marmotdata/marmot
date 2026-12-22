<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import '@marmotdata/elements/toolbar.js';
	import '@marmotdata/elements/filter-pill.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { severityRank, worstAdvisory } from '#lib/plugins/advisories.ts';
	import {
		checkPluginUpdates,
		getPluginUpdatesStatus,
		PluginUpdatesUnavailableError
	} from '#lib/plugins/api.ts';
	import {
		chooseVersion,
		confirmRollback,
		confirmReset,
		confirmRemove,
		install,
		setPinned,
		updateToLatest,
		type PluginChange
	} from '#lib/plugins/actions.ts';
	import type { PluginUpdatesStatus, PluginVersionStatus } from '#lib/plugins/types.ts';
	import type { PluginRowAction } from '#components/settings/plugins/pluginVersionsColumns.ts';
	import PluginUpdatesHeader from '#components/settings/plugins/PluginUpdatesHeader.svelte';
	import PluginVersionsTable from '#components/settings/plugins/PluginVersionsTable.svelte';
	import PluginVersionPicker from '#components/settings/plugins/PluginVersionPicker.svelte';
	import LocalRunnerPanel from '#components/settings/plugins/LocalRunnerPanel.svelte';
	import CommunityPlugins from '#components/settings/plugins/CommunityPlugins.svelte';

	// Core plugins, community plugins and what plugins' tools may do are tabs; ?tab= opens one, so a link can point at it
	type Tab = 'core' | 'community' | 'tools';
	const asked = page.url.searchParams.get('tab');
	let tab = $state<Tab>(asked === 'community' || asked === 'tools' ? asked : 'core');
	let communityUpdates = $state(0);

	// The table's default order puts what needs attention first, worst first: a plugin with a
	// critical advisory outranks one with a low one, which outranks a plain update, which outranks
	// nothing to do. Everything tied on that is then just alphabetical.
	function severityOf(p: PluginVersionStatus): number {
		const worst = worstAdvisory(p.advisories);
		return worst ? severityRank(worst.severity) : -1;
	}

	const canManage = $derived(holdsAtRoot($myAccess, 'ingestion:manage'));

	let status = $state<PluginUpdatesStatus | null>(null);
	let loading = $state(true);
	let unavailable = $state(false);
	let loadError = $state('');
	let checking = $state(false);
	let search = $state('');
	let updatesOnly = $state(false);
	// Only installed plugins run anywhere, so they show first; the rest can be installed from here
	let installedOnly = $state(true);
	// The plugin a change is in flight for; while set, every row's actions are disabled so a second
	// change can never overlap it, here or from the version picker.
	let busyId = $state<string | null>(null);
	// Held by id, not the plugin object itself, so a reload while the picker is open (another tab,
	// or the index check finishing) shows it fresh data rather than what was there when it opened.
	let pickerPluginId = $state<string | null>(null);
	let pickerBusyVersion = $state<string | null>(null);

	let pickerPlugin = $derived(status?.plugins.find((p) => p.id === pickerPluginId) ?? null);

	async function load() {
		loading = true;
		loadError = '';
		unavailable = false;
		try {
			status = await getPluginUpdatesStatus();
		} catch (err) {
			if (err instanceof PluginUpdatesUnavailableError) unavailable = true;
			else loadError = err instanceof Error ? err.message : m.plugin_versions_load_error();
		} finally {
			loading = false;
		}
	}

	onMount(load);

	// A plugin that isn't installed runs nowhere, so nothing about it needs attention
	const needsAttention = (p: PluginVersionStatus) =>
		p.installed && (p.update_available || p.advisories.length > 0);
	let needsAttentionCount = $derived(status ? status.plugins.filter(needsAttention).length : 0);
	let installedCount = $derived(status ? status.plugins.filter((p) => p.installed).length : 0);

	let visiblePlugins = $derived.by(() => {
		if (!status) return [];
		const q = search.trim().toLowerCase();
		return status.plugins
			.filter((p) => !updatesOnly || needsAttention(p))
			.filter((p) => !installedOnly || p.installed)
			.filter((p) => !q || p.name.toLowerCase().includes(q) || p.id.toLowerCase().includes(q))
			.sort(
				(a, b) =>
					severityOf(b) - severityOf(a) ||
					Number(b.update_available) - Number(a.update_available) ||
					a.name.localeCompare(b.name)
			);
	});

	async function handleCheck() {
		checking = true;
		try {
			const res = await checkPluginUpdates();
			toasts.success(
				res.updated ? m.plugin_versions_check_success() : m.plugin_versions_check_up_to_date()
			);
			await load();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.plugin_versions_check_error());
		} finally {
			checking = false;
		}
	}

	/**
	 * Runs a change, marking the plugin busy while it does. Reloads in `finally`, whether it
	 * succeeded, failed outright, or was saved but not installed yet (a 502), so the table always
	 * shows what the server actually has: the stored version, and a per-plugin error if there is one.
	 * A null change (declined, or nothing to do) is a no-op.
	 */
	async function apply(p: PluginVersionStatus, change: PluginChange | null) {
		if (!change) return;
		busyId = p.id;
		try {
			await change.run();
			toasts.success(change.successMessage);
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : change.errorMessage);
		} finally {
			busyId = null;
			await load();
		}
	}

	function handleAction(p: PluginVersionStatus, action: PluginRowAction) {
		switch (action) {
			case 'latest':
				apply(p, updateToLatest(p));
				break;
			case 'choose':
				pickerPluginId = p.id;
				break;
			case 'pin':
				apply(p, setPinned(p, true));
				break;
			case 'unpin':
				apply(p, setPinned(p, false));
				break;
			case 'rollback':
				confirmRollback(p).then((change) => apply(p, change));
				break;
			case 'reset':
				confirmReset(p).then((change) => apply(p, change));
				break;
			case 'install':
				apply(p, install(p));
				break;
			case 'remove':
				confirmRemove(p).then((change) => apply(p, change));
				break;
		}
	}

	async function handleChooseVersion(version: string) {
		const p = pickerPlugin;
		if (!p) return;
		pickerBusyVersion = version;
		const change = chooseVersion(p, version);
		try {
			await change.run();
			toasts.success(change.successMessage);
			pickerPluginId = null;
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : change.errorMessage);
		} finally {
			pickerBusyVersion = null;
			await load();
		}
	}
</script>

<svelte:head>
	<title>{m.settings_plugins()} · {m.settings_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-8)">
	<mm-page-header heading={m.settings_plugins()}></mm-page-header>

	<mm-tabs
		label={m.plugins_tabs_label()}
		value={tab}
		onmm-tab-change={(e: CustomEvent<{ value: string }>) => (tab = e.detail.value as Tab)}
	>
		<mm-tab value="core" icon="extension">{m.plugins_tab_core()}</mm-tab>
		<mm-tab value="community" icon="public" count={communityUpdates || undefined}>
			{m.plugins_tab_community()}
		</mm-tab>
		<mm-tab value="tools" icon="construction">{m.changes_tools_tab()}</mm-tab>
		<mm-tab-panel value="core">
			{#if tab === 'core'}
				<div class="mm-stack" style="--mm-gap: var(--space-8)">
					{#if unavailable}
						<mm-empty-state
							heading={m.plugin_versions_unavailable_heading()}
							description={m.plugin_versions_unavailable_body()}
						></mm-empty-state>
					{:else if loading}
						<mm-skeleton loading count={3}></mm-skeleton>
					{:else if loadError}
						<mm-callout tone="danger" heading={m.plugin_versions_load_error_heading()}>
							{loadError}
							<mm-button slot="actions" size="sm" icon="refresh" onclick={load}>
								{m.common_retry()}
							</mm-button>
						</mm-callout>
					{:else if status}
						<PluginUpdatesHeader {status} {canManage} {checking} onCheck={handleCheck} />

						<mm-section heading={m.plugin_versions_table_label()}>
							<div class="mm-stack" style="--mm-gap: var(--space-3)">
								<mm-toolbar label={m.plugin_versions_filter_label()}>
									<mm-search-field
										label={m.plugin_versions_search()}
										hide-label
										placeholder={m.plugin_versions_search()}
										shortcut="/"
										value={search}
										style="inline-size: min(18rem, 100%)"
										oninput={(e: Event) => (search = (e.currentTarget as HTMLInputElement).value)}
									></mm-search-field>
									<mm-filter-pill
										pressed={installedOnly}
										count={installedCount}
										onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
											(installedOnly = e.detail.pressed)}
									>
										{m.plugin_versions_installed_only()}
									</mm-filter-pill>
									{#if needsAttentionCount > 0}
										<mm-filter-pill
											pressed={updatesOnly}
											count={needsAttentionCount}
											onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
												(updatesOnly = e.detail.pressed)}
										>
											{m.plugin_versions_updates_only()}
										</mm-filter-pill>
									{/if}
								</mm-toolbar>

								{#if status.plugins.length === 0}
									<mm-empty-state
										compact
										heading={m.plugin_versions_none_heading()}
										description={m.plugin_versions_none_body()}
									></mm-empty-state>
								{:else}
									<PluginVersionsTable
										plugins={visiblePlugins}
										{canManage}
										disabled={busyId !== null}
										{busyId}
										onAction={handleAction}
									/>
								{/if}
							</div>
						</mm-section>
					{/if}
				</div>
			{/if}
		</mm-tab-panel>
		<mm-tab-panel value="community">
			<!-- Loaded once and kept, so its count stays on the tab while Core is shown -->
			<CommunityPlugins onUpdatesChange={(count) => (communityUpdates = count)} />
		</mm-tab-panel>
		<mm-tab-panel value="tools">
			{#if tab === 'tools'}<LocalRunnerPanel />{/if}
		</mm-tab-panel>
	</mm-tabs>
</div>

<PluginVersionPicker
	plugin={pickerPlugin}
	busyVersion={pickerBusyVersion}
	onChoose={handleChooseVersion}
	onClose={() => (pickerPluginId = null)}
/>
