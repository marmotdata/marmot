<script lang="ts">
	import { resolve } from '$app/paths';
	import { onMount, tick } from 'svelte';
	import { afterNavigate, goto } from '$app/navigation';
	import { MediaQuery } from 'svelte/reactivity';
	import { html, nothing } from 'lit';
	import { page } from '$app/state';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table.js';
	import { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { myAccess, holdsAtRoot } from '#lib/iam/myAccess.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { rowMenu, type RowMenuItem } from '#lib/users/cells.ts';
	import {
		listModels,
		deleteModel,
		getModelUsage,
		getSensitiveData,
		testModel,
		updateModel,
		getModelDefaults,
		setModelDefaults,
		type ModelConnection,
		type ModelDefaults,
		type ModelLocation,
		type ModelUsage as Usage,
		type SensitiveDataState
	} from '#lib/models/api.ts';
	import { inputOf } from '#lib/models/form.ts';
	import { locations, modelAndLocation } from '#lib/models/location.ts';
	import { awaitsChoice, lacksLocation, stopsAt } from '#lib/models/sensitive.ts';
	import { costWords, lastMonths, tokenWords } from '#lib/models/usage.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import ModelUsage from '#components/settings/models/ModelUsage.svelte';
	import SensitiveBasis from '#components/settings/models/SensitiveBasis.svelte';
	import SensitiveData from '#components/settings/models/SensitiveData.svelte';
	import ModelDialog from '#components/settings/models/ModelDialog.svelte';
	import ConfiguredModelDialog from '#components/settings/models/ConfiguredModelDialog.svelte';

	let canManage = $derived(holdsAtRoot($myAccess, 'models:manage'));

	let models = $state<ModelConnection[]>([]);
	// Only the server's configuration may add models, so this page shows them and offers no change to them
	let managed = $state(false);
	let canEdit = $derived(canManage && !managed);
	let defaults = $state<ModelDefaults>({ chat_model_id: '', tasks_model_id: '' });
	let rule = $state<SensitiveDataState | null>(null);
	let usage = $state<Usage | null>(null);
	let sensitive = $state<SensitiveData>();
	let usageDialog = $state<ModelUsage>();
	let loading = $state(true);
	let error = $state('');
	let dialog = $state<ModelDialog>();
	let configDialog = $state<ConfiguredModelDialog>();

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
		}
	}

	// Someone who followed a link here to connect a model, from Ask Marmot or an agent, goes back to it once one is
	let cameFrom = $state('');
	afterNavigate(({ type, from }) => {
		if (type === 'link' && from && !from.route.id?.startsWith('/settings'))
			cameFrom = from.url.pathname + from.url.search;
	});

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

	// With no model there is only one thing to do here, so the form is already open
	let offered = false;
	$effect(() => {
		if (offered || loading || error || !dialog) return;
		offered = true;
		if (!models.length && page.url.hash !== '#conversations') dialog.open(null);
	});

	let conflicts = $derived(models.filter((c) => c.name_conflict));

	// Saving forgets the last test, so a model that did not work is tried again rather than looking well
	async function stillFails(before: ModelConnection | undefined) {
		if (before?.last_test_ok === false)
			await testModel(before.id, m.models_test_error()).catch(() => {}); // Then it shows as never tested
	}

	// The only model, while whoever connected it on this visit has just read in the form what the warning says
	let answered = $state('');

	async function saved(conn: ModelConnection, added: boolean) {
		const first = added && !models.length;
		answered = first && conn.location ? conn.id : '';
		const before = models.find((c) => c.id === conn.id);
		models = added
			? [...models, conn].sort((a, b) => a.name.localeCompare(b.name))
			: models.map((c) => (c.id === conn.id ? conn : c));
		const fails = conn.last_test_ok === false;
		if (fails) toasts.warning(m.models_saved_failing({ name: conn.name }));
		else
			toasts.success(
				added ? m.models_created({ name: conn.name }) : m.models_updated({ name: conn.name })
			);
		if (first && cameFrom && !fails) {
			await assistant.refresh();
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- an address this app was at
			await goto(cameFrom);
			await tick();
			// They came to ask something. An open panel is the last one on the page
			return [...document.querySelectorAll<HTMLElement>('mm-composer')].pop()?.focus();
		}
		void (conn.last_test_ok == null ? stillFails(before) : Promise.resolve()).then(refresh);
	}

	async function runTest(conn: ModelConnection) {
		toasts.info(m.models_testing({ name: conn.name }));
		try {
			const result = await testModel(conn.id, m.models_test_error());
			if (!result.ok) toasts.error(result.message);
			else if (result.warning) toasts.warning(result.warning);
			else toasts.success(m.models_works({ name: conn.name }));
			await refresh();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.models_test_error());
		}
	}

	async function setLocation(conn: ModelConnection, location: ModelLocation) {
		try {
			const saved = await updateModel(
				conn.id,
				{ ...inputOf(conn), location },
				m.models_update_error()
			);
			models = models.map((c) => (c.id === saved.id ? saved : c));
			toasts.success(m.models_updated({ name: conn.name }));
			await stillFails(conn);
			void refresh();
		} catch (err) {
			toasts.error(err instanceof Error ? err.message : m.models_update_error());
		}
	}

	async function remove(conn: ModelConnection) {
		const ok = await MmConfirmDialog.confirm({
			heading: m.models_delete_heading({ name: conn.name }),
			body:
				answersChat(conn, defaults) || runsAgents(conn, defaults) || conn.agent_count
					? m.models_delete_body()
					: m.models_delete_unused_body(),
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

	// Lines the text of a quiet button up with what is above it
	const OUTDENT = 'margin-inline-start:calc(-1 * var(--space-3))';

	const answersChat = (c: ModelConnection, d: ModelDefaults) =>
		c.id === (d.chat_model_id || d.chat_in_use_id);
	const runsAgents = (c: ModelConnection, d: ModelDefaults) =>
		c.id === (d.tasks_model_id || d.tasks_in_use_id);

	function usedFor(c: ModelConnection, d: ModelDefaults) {
		const count = c.agent_count ?? 0;
		const [chat, agents] = [answersChat(c, d), runsAgents(c, d)];
		if (agents) return chat ? m.models_used_both() : m.models_used_agents();
		if (!count) return chat ? m.models_used_chat() : '';
		return html`${chat ? `${m.models_used_chat()}, ` : nothing}<a
				style="color: var(--mm-primary); text-decoration: underline; text-underline-offset: 2px"
				href=${resolve(`/agents?model=${encodeURIComponent(c.id)}`)}
				>${m.models_agents_count({ count, formatted: formatNumber(count) })}</a
			>`;
	}

	const show = (c: ModelConnection) =>
		canEdit && !c.read_only ? dialog?.open(c) : configDialog?.open(c);

	const actions: Record<string, (c: ModelConnection) => void> = {
		chat: (c) => chooseDefault('chat_model_id', c.id),
		agents: (c) => chooseDefault('tasks_model_id', c.id),
		show,
		test: runTest,
		delete: remove
	};

	function menuItems(c: ModelConnection, d: ModelDefaults): RowMenuItem[] {
		const editable = canEdit && !c.read_only;
		const items: (RowMenuItem | false)[] = [
			canManage &&
				!d.chat_from_config &&
				!answersChat(c, d) && { value: 'chat', label: m.models_use_for_chat(), icon: 'forum' },
			canManage &&
				!d.tasks_from_config &&
				!runsAgents(c, d) && {
					value: 'agents',
					label: m.models_use_for_agents(),
					icon: 'smart-toy'
				},
			editable
				? { value: 'show', label: m.common_edit(), icon: 'edit' }
				: { value: 'show', label: m.models_view_button(), icon: 'visibility' },
			canManage && { value: 'test', label: m.models_test_row_button(), icon: 'play-arrow' },
			editable && { value: 'delete', label: m.common_delete(), icon: 'delete', danger: true }
		];
		return items.filter((i) => !!i);
	}

	// Where a model runs is asked for only while the rule goes by it, since one nobody has placed gets no sensitive data
	const placeMenu = (c: ModelConnection, alone: boolean) =>
		html`<mm-menu-button
			variant="ghost"
			size="sm"
			style=${alone ? OUTDENT : ''}
			label=${m.models_location_ask()}
		>
			<mm-menu
				label=${m.models_location_ask()}
				@mm-select=${(e: CustomEvent<{ value: string }>) =>
					setLocation(c, e.detail.value as ModelLocation)}
			>
				${locations.map(
					(l) =>
						html`<mm-menu-item value=${l.value} description=${l.help()}>${l.label()}</mm-menu-item>`
				)}
			</mm-menu>
		</mm-menu-button>`;

	const cost = (c: ModelConnection, u: Usage | null) => {
		const used = u?.connections.find((x) => x.connection_id === c.id);
		return html`<mm-button
			variant="ghost"
			size="sm"
			style=${OUTDENT}
			@click=${() => usageDialog?.open()}
			>${!u ? m.models_usage_open() : used?.calls ? costWords(used) || tokenWords(used) : m.models_usage_none_yet()}</mm-button
		>`;
	};

	const small = new MediaQuery('max-width: 40rem', false);
	const medium = new MediaQuery('max-width: 90rem', false);
	// The open Ask Marmot panel leaves the table as little room as a phone does
	let narrow = $derived(small.current || (medium.current && assistant.open));

	// Cells are drawn inside the table, where this page's styles do not reach
	const CELL =
		'display:flex;flex-direction:column;align-items:flex-start;gap:var(--space-1);max-inline-size:100%';
	const LINE =
		'display:flex;align-items:center;gap:var(--space-2);max-inline-size:100%;min-inline-size:0';

	function modelCell(c: ModelConnection, d: ModelDefaults, u: Usage | null, asks: boolean) {
		const unplaced = asks && !c.location && canEdit && !c.read_only;
		const under = modelAndLocation({
			model: c.model === c.name ? '' : c.model,
			location: c.location
		});
		return html`<span style=${CELL}
			><span style=${LINE}
				><span>${c.name}</span>${
					c.last_test_ok === false
						? html`<mm-button
								variant="ghost"
								size="sm"
								icon="error"
								title=${c.last_test_message ?? ''}
								@click=${() => show(c)}
								>${m.models_not_working()}</mm-button
							>`
						: nothing
				}</span
			><span style=${LINE}
				>${
					under
						? html`<mm-text variant="caption" tone="secondary" truncate title=${c.model}
								>${under}</mm-text
							>`
						: nothing
				}${unplaced ? placeMenu(c, !under) : nothing}</span
			>${narrow ? html`<span>${usedFor(c, d)}</span>${cost(c, u)}` : nothing}</span
		>`;
	}

	let columns = $derived.by<DataTableColumn<ModelConnection>[]>(() => {
		// The table draws its cells again only for new columns, so what they show besides the row is read here
		const [d, u, asks] = [defaults, usage, !!rule && rule.allowed !== 'any'];
		const all: (DataTableColumn<ModelConnection> | false)[] = [
			{
				key: 'name',
				header: m.models_col_model(),
				minWidth: narrow ? 200 : 230,
				render: (c) => modelCell(c, d, u, asks)
			},
			!narrow && {
				key: 'agent_count',
				header: m.models_col_used_for(),
				minWidth: 230,
				render: (c) => usedFor(c, d)
			},
			!narrow && {
				key: 'month',
				header: m.models_col_month(),
				minWidth: 130,
				render: (c) => cost(c, u)
			},
			{
				key: 'actions',
				header: m.common_actions(),
				width: 88,
				minWidth: 88,
				align: 'end',
				render: (c) =>
					html`<span style="text-align:start"
						>${rowMenu(m.models_actions_for({ name: c.name }), menuItems(c, d), (value) =>
							actions[value]?.(c)
						)}</span
					>`
			}
		];
		return all.filter((c) => !!c);
	});

	// One warning at a time, the first that has something to do about it
	let warning = $derived.by(() => {
		if (!canManage || !models.length) return '';
		if (conflicts.length) return m.models_name_conflict_detail({ name: conflicts[0].name });
		if (!defaults.chat_in_use_id) return m.models_no_chat();
		if (!defaults.tasks_in_use_id) return m.models_no_agents();
		if (!rule) return '';
		const chat = stopsAt(rule, models, defaults.chat_in_use_id);
		const agents = stopsAt(rule, models, defaults.tasks_in_use_id);
		// An agent may have picked another than the defaults
		const picked = models.filter((c) => c.agent_count);
		for (const { id } of [chat, agents, ...picked].filter((c) => !!c)) {
			const c = stopsAt(rule, models, id);
			const where = lacksLocation(c, canEdit);
			if (c && where === 'here') return m.models_stops_unplaced({ name: c.name });
			if (c && where) return m.models_stops_unplaced_config({ name: c.name });
		}
		if (answered && !rule.chosen && models.length === 1 && models[0].id === answered) return '';
		if (chat) return m.models_stops_chat({ name: chat.name });
		return agents ? m.models_stops_agents({ name: agents.name }) : '';
	});
</script>

<svelte:head>
	<title>{m.settings_models()} · {m.settings_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-6)">
	<mm-page-header
		heading={m.settings_models()}
		compact
		description={managed
			? m.models_managed()
			: $myAccess.checked && !canManage
				? m.models_read_only()
				: ''}
	>
		{#if canEdit}
			<mm-button slot="actions" variant="primary" icon="add" onclick={() => dialog?.open(null)}>
				{m.models_add_button()}
			</mm-button>
		{/if}
	</mm-page-header>

	{#if canManage && models.length && rule && awaitsChoice(rule)}
		<mm-callout tone="warning" heading={m.models_sensitive_banner_heading()}>
			{m.models_sensitive_banner_body()}
			<SensitiveBasis />
			<mm-button slot="actions" size="sm" onclick={() => sensitive?.save({ allowed: 'local' })}>
				{m.models_sensitive_allowed_local()}
			</mm-button>
			<mm-button
				slot="actions"
				size="sm"
				onclick={() => sensitive?.save({ allowed: 'local_private' })}
			>
				{m.models_sensitive_allowed_local_private()}
			</mm-button>
			<mm-button slot="actions" size="sm" onclick={() => sensitive?.save({})}>
				{m.models_sensitive_allowed_any()}
			</mm-button>
		</mm-callout>
	{:else if warning}
		<mm-callout tone="warning" compact>{warning}</mm-callout>
	{/if}

	{#if !loading && !error && models.length === 0}
		<mm-empty-state
			heading={m.models_none_yet()}
			description={canManage ? m.models_empty_hint() : m.models_empty_ask_admin()}
			seed={4}
		></mm-empty-state>
	{:else}
		<mm-data-table
			style:--mm-row={narrow ? '132px' : '68px'}
			label={m.settings_models()}
			{columns}
			rows={models}
			row-key="id"
			loading={loading && models.length === 0}
			{error}
			onmm-retry={load}
		></mm-data-table>
	{/if}
	{#if rule && (models.length || page.url.hash === '#conversations')}
		<!-- The banner asks the same until someone has chosen -->
		<div hidden={canManage && models.length > 0 && awaitsChoice(rule)}>
			<SensitiveData bind:this={sensitive} bind:rule {models} {canManage} />
		</div>
	{/if}
</div>

<ModelUsage bind:this={usageDialog} />
<ConfiguredModelDialog bind:this={configDialog} />
{#if canEdit}
	<ModelDialog
		bind:this={dialog}
		{models}
		allowed={rule?.allowed}
		asksLocation={!!rule && (rule.allowed !== 'any' || awaitsChoice(rule))}
		onSaved={saved}
	/>
{/if}
