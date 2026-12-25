<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { formatDate, formatNumber } from '#lib/utils/format.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import type { Asset, FieldAnnotation } from '#lib/assets/types.ts';
	import { m } from '#lib/paraglide/messages.js';
	import {
		applyAnnotations,
		fieldPath,
		parseSchema,
		pathOfRow,
		WHOLE_SCHEMA
	} from './schemaColumns';
	import FieldTermsDrawer from './FieldTermsDrawer.svelte';
	import { resolve } from '$app/paths';
	import { toast } from '@marmotdata/elements/toast.js';
	import { knowledgeAbout, type KnowledgeAboutItem } from '#lib/knowledge/api.ts';
	import {
		inRow,
		isPlaced,
		isShown,
		knownColumns,
		NOTHING,
		withKey,
		withPersonal,
		plainPath
	} from './columnFacts.ts';
	import ColumnFactsPanel from './ColumnFactsPanel.svelte';
	import ColumnRowFacts from './ColumnRowFacts.svelte';
	import './schemaOutline.ts';
	import '@marmotdata/elements/code-sample.js';
	import type { MenuSelectDetail } from '@marmotdata/elements/classes/menu.js';
	import type { MmConfirmDialog } from '@marmotdata/elements/classes/confirm-dialog.js';
	import type {
		MmFieldChangeDetail,
		MmSelectFieldDetail,
		MmTermDetail,
		MmUnlinkTermDetail
	} from '@marmotdata/elements/classes/schema-table.js';

	// The Schema tab: the outline (with its own JSON and YAML views) for the selected schema, and adding, editing or removing a schema in place.
	let {
		asset,
		pointsTo = [],
		pointedFrom = []
	}: {
		asset: Asset;
		/** The tables that this one's keys lead to, and those whose keys lead to it. */
		pointsTo?: Asset[];
		pointedFrom?: Asset[];
	} = $props();

	let canManageAssets = $derived(auth.hasPermission('assets', 'manage'));

	let schemas = $state<Record<string, unknown>>({});
	let activeKey = $state('');
	let mode = $state<'view' | 'add' | 'edit'>('view');
	let draftName = $state('');
	let draftContent = $state('');
	let nameError = $state('');
	let contentError = $state('');
	let saving = $state(false);
	let deleteDialog = $state<MmConfirmDialog>();

	// The field whose glossary terms are open in the picker. The outline's field panel is where everything else about a field is changed.
	let termsField = $state<TermsField | null>(null);
	let termBusy = $state<string | null>(null);

	let keys = $derived(Object.keys(schemas));
	let parsed = $derived(activeKey && activeKey in schemas ? parseSchema(schemas[activeKey]) : null);
	let exampleText = $derived(
		parsed?.example && typeof parsed.example === 'object' && Object.keys(parsed.example).length > 0
			? JSON.stringify(parsed.example, null, 2)
			: ''
	);

	let annotations = $derived((asset.field_annotations ?? []).filter((a) => a.schema === activeKey));
	let keyColumns = $derived(asset.table_facts?.key ?? []);
	const HELD_BY = {
		tag: { column: m.schema_personal_by_table_tag, table: m.schema_uncounted_sensitive_tag },
		term: { column: m.schema_personal_by_table_term, table: m.schema_uncounted_sensitive_term },
		description: {
			column: m.schema_personal_by_table_description,
			table: m.schema_uncounted_sensitive_description
		},
		name: { column: m.schema_personal_by_table_name, table: m.schema_uncounted_sensitive_name }
	};
	const PERSONAL_BY = {
		name: m.schema_personal_by_name,
		label: m.schema_personal_by_label,
		description: m.schema_personal_by_description,
		field: m.schema_personal_by_field,
		schema: m.schema_personal_by_schema
	};
	let personal = $derived(
		new Map<string, keyof typeof PERSONAL_BY>([
			// Marmot goes by the path alone, so a mark in one schema holds in the others. One that is here as well can be taken back here.
			...(asset.field_annotations ?? [])
				.filter(
					(a) =>
						a.pii &&
						a.schema !== activeKey &&
						a.path !== WHOLE_SCHEMA &&
						!annotations.some((own) => own.pii && plainPath(own.path) === plainPath(a.path))
				)
				.map((a) => [plainPath(a.path), 'schema'] as const),
			...(asset.personal_columns ?? []).map((c) => [plainPath(c.path), c.by] as const)
		])
	);
	let columns = $derived(
		parsed
			? withKey(
					withPersonal(
						applyAnnotations(parsed.columns, annotations, (id) =>
							resolve('/glossary/[[id]]', { id })
						),
						personal,
						!!asset.held_by
					),
					keyColumns
				)
			: []
	);

	// What is known of the columns: what the source declares, what Marmot counted and what people kept
	let words = $state<KnowledgeAboutItem[]>([]);
	let openField = $state('');
	let changingFact = $state(false);
	let savingMarks = $state(0);
	let factsPanel = $state<HTMLElement>();
	// Columns by their path, as the facts name them, with what the outline calls their rows
	let rows = $derived(new Map((parsed?.columns ?? []).map((c) => [fieldPath(c, c.name), c.name])));
	let known = $derived(
		new Map(
			[...knownColumns(asset, words, [...rows.keys()])].map(([path, k]) => [
				rows.get(path) ?? path,
				k
			])
		)
	);
	let knownRows = $derived([...known].filter(([, k]) => inRow(k)));
	let knownPaths = $derived(new Set(knownRows.map(([path]) => path)));
	let keptPaths = $derived(new Set(knownRows.filter(([, k]) => k.words.length).map(([p]) => p)));
	// In a long table the few columns that something is known of are many screens apart
	let fewKnown = $derived(
		columns.length > 30 && knownRows.length > 0 && knownRows.length * 2 <= columns.length
	);
	let onlyKnown = $state(false);
	let shownColumns = $derived(
		fewKnown && onlyKnown
			? // A line turned off just now can still be undone where it stood
				columns.filter((c) => knownPaths.has(c.name) || known.get(c.name)?.turnedOff.length)
			: columns
	);
	let openKnown = $derived(known.get(openField));
	let openPath = $derived(pathOfRow(parsed?.columns ?? [], openField));
	let personalBy = $derived(personal.get(plainPath(openPath)));
	let unplaced = $derived(!!openPath && !!parsed && !isPlaced(parsed.source, openPath));
	let fixed = $derived(
		personalBy
			? PERSONAL_BY[personalBy]()
			: asset.held_by
				? HELD_BY[asset.held_by.by].column({ what: asset.held_by.what ?? '' })
				: ''
	);
	// Whoever decides which models may get personal data also says which table has none: a press on the page, by an administrator
	const canSayNotPeople = auth.hasPermission('models', 'manage');
	let uncounted = $derived(asset.table_facts?.uncounted);
	let people = $derived(asset.table_facts?.people);
	// Where nothing is counted the page says so once, above the columns
	let leftOut = $derived(
		!uncounted && !!openPath && !!people?.columns?.some((c) => plainPath(c) === plainPath(openPath))
	);
	let provider = $derived(asset.providers?.[0] ?? m.schema_known_source());
	// What points at the table stands on the first column of its key
	let isKey = $derived(!!openPath && keyColumns[0]?.toLowerCase() === openPath.toLowerCase());
	const canViewPipelines =
		auth.hasPermission('ingestion', 'view') || auth.hasPermission('ingestion', 'manage');
	const UNCOUNTED = {
		off: m.schema_uncounted_off,
		too_large: m.schema_uncounted_too_large,
		too_slow: m.schema_uncounted_too_slow,
		sensitive: m.schema_uncounted_sensitive,
		failed: m.schema_uncounted_failed,
		waiting: m.schema_uncounted_waiting
	};

	$effect(() => {
		const id = asset.id;
		const stop = new AbortController();
		words = [];
		knowledgeAbout(id, { sources: ['direct'], readable: true, limit: 100 }, stop.signal)
			.then((page) => (words = page.entries.filter((e) => e.field)))
			// The rows then say less, which is no reason for an error
			.catch(() => {});
		return () => stop.abort();
	});

	// Turns off a line that Marmot counted or a test showed, or takes that back, and shows what is told since
	const changeFact = (method: 'DELETE' | 'PUT', line: string) =>
		changeFacts(method, 'table-facts', line);

	// Lifts what Marmot thinks of the table by its name and columns, or takes that back
	const setNotPeople = (is: boolean) =>
		changeFacts(
			is ? 'PUT' : 'DELETE',
			'not-about-people',
			'',
			is ? { name: asset.name, signs: shownSigns() } : undefined
		);

	// Only what this page showed is accepted: a column that came since has the server refuse
	const shownSigns = () => (people?.signs ?? []).filter((c) => isShown(asset.schema, c));

	async function changeFacts(method: 'DELETE' | 'PUT', what: string, line = '', body?: object) {
		// The page may be on another table by the time of the answer
		const of = asset;
		const turn = ++asked;
		changingFact = true;
		try {
			const response = await fetchApi(
				`/assets/${what}/${encodeURIComponent(of.id)}${line && `/${encodeURIComponent(line)}`}`,
				{ method, body: body && JSON.stringify(body) }
			);
			const data = await response.json().catch(() => ({}));
			if (!response.ok) throw new Error(data.error || m.schema_error_unknown());
			if (isNewest(of, turn)) takeFacts(of, data);
		} catch (err) {
			const error = err instanceof Error ? err.message : m.schema_error_unknown();
			toasts.error(
				line ? m.schema_field_saved_error({ error }) : m.schema_not_people_error({ error })
			);
		}
		changingFact = false;
		// The button that was pressed was off meanwhile or is gone, so it or the one that takes it back has the focus
		await tick();
		if (asset !== of) return;
		if (line) factsPanel?.querySelector<HTMLElement>(`[data-line="${line}"]`)?.focus();
		else document.querySelector<HTMLElement>('[data-not-people]')?.focus();
	}
	let termsFieldTerms = $derived(
		termsField ? fieldTerms(termsField.schema, termsField.path) : ([] as FieldTerm[])
	);

	type FieldTerm = FieldAnnotation['glossary_terms'][number];
	// shown is the field as the outline names it, which is not always what its markers are kept under
	type TermsField = { schema: string; path: string; shown: string };

	function fieldTerms(schema: string, path: string): FieldTerm[] {
		return (
			asset.field_annotations?.find((a) => a.schema === schema && a.path === path)
				?.glossary_terms ?? []
		);
	}

	// Reads only the asset, never the state it writes, so an asset without a schema does not loop on a fresh empty object
	$effect(() => {
		const next = (asset?.schema ?? {}) as Record<string, unknown>;
		schemas = next;
		const current = untrack(() => activeKey);
		if (!current || !(current in next)) activeKey = Object.keys(next)[0] ?? '';
	});

	async function saveSchemas(updated: Record<string, unknown>): Promise<boolean> {
		if (!asset?.id) return false;
		saving = true;
		try {
			const response = await fetchApi(`/assets/${asset.id}`, {
				method: 'PUT',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ schema: updated })
			});
			if (!response.ok) {
				const data = await response.json().catch(() => ({}));
				throw new Error(data.error || m.schema_error_unknown());
			}
			schemas = updated;
			asset.schema = updated;
			void readMarks();
			return true;
		} catch (err) {
			toasts.error(
				m.schema_update_error_generic({
					error: err instanceof Error ? err.message : m.schema_error_unknown()
				})
			);
			return false;
		} finally {
			saving = false;
		}
	}

	function startAdd() {
		draftName = '';
		draftContent = '';
		nameError = '';
		contentError = '';
		mode = 'add';
	}

	function startEdit() {
		const v = schemas[activeKey];
		draftName = activeKey;
		draftContent = typeof v === 'string' ? v : JSON.stringify(v, null, 2);
		nameError = '';
		contentError = '';
		mode = 'edit';
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		const name = draftName.trim();
		const content = draftContent.trim();
		nameError = name ? '' : m.asset_page_schema_name_required();
		contentError = content ? '' : m.asset_page_schema_content_required();
		if (nameError || contentError) return;
		const updated = { ...schemas };
		if (mode === 'edit' && activeKey !== name) delete updated[activeKey];
		updated[name] = content;
		if (await saveSchemas(updated)) {
			activeKey = name;
			mode = 'view';
		}
	}

	function onMore(e: CustomEvent<MenuSelectDetail>) {
		if (e.detail.value === 'edit') startEdit();
		if (e.detail.value === 'delete') deleteDialog?.show();
	}

	// Answers can come in another order than they were asked for. One that comes after a later one's may know less or more, so both are left for a new look.
	let asked = 0;
	let answered = 0;
	function isNewest(of: Asset, turn: number): boolean {
		if (of !== asset) return true;
		if (turn < answered) {
			void readMarks();
			return false;
		}
		answered = turn;
		return true;
	}

	function takeFacts(of: Asset, data: Partial<Asset>) {
		of.column_facts = data.column_facts ?? [];
		of.joins = data.joins ?? [];
		of.tested_keys = data.tested_keys ?? [];
		of.table_facts = data.table_facts;
		of.held_by = data.held_by;
	}

	function takeMarks(
		of: Asset,
		turn: number,
		data: Partial<Asset> & { annotations?: FieldAnnotation[] }
	) {
		if (!isNewest(of, turn)) return;
		of.field_annotations = data.annotations ?? [];
		of.personal_columns = data.personal_columns;
		takeFacts(of, data);
	}

	// What is told of the columns goes by the schema as well
	async function readMarks() {
		const of = asset;
		const turn = ++asked;
		const response = await fetchApi(`/assets/field-annotations/${encodeURIComponent(of.id)}`).catch(
			() => undefined
		);
		const data = response?.ok ? await response.json().catch(() => undefined) : undefined;
		if (data) takeMarks(of, turn, data);
	}

	async function setField(
		path: string,
		change: Partial<Record<'pii' | 'certified', boolean>> & {
			description?: string;
			glossary_term_ids?: string[];
		},
		schema = activeKey
	) {
		// The page may be on another table by the time of the answer
		const of = asset;
		if (!of?.id || !path) return false;
		const turn = ++asked;
		if (change.pii !== undefined) savingMarks++;
		try {
			const response = await fetchApi(`/assets/field-annotations/${encodeURIComponent(of.id)}`, {
				method: 'PUT',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ schema, path, ...change })
			});
			const data = await response.json().catch(() => ({}));
			if (!response.ok) throw new Error(data.error || m.schema_error_unknown());
			takeMarks(of, turn, data);
			return true;
		} catch (err) {
			toasts.error(
				m.schema_field_saved_error({
					error: err instanceof Error ? err.message : m.schema_error_unknown()
				})
			);
			return false;
		} finally {
			if (change.pii !== undefined) savingMarks--;
		}
	}

	// The panel waits for the save, so a switch that could not be saved goes back
	function onFieldChange(e: CustomEvent<MmFieldChangeDetail>) {
		e.detail.waitUntil(setField(fieldPath(e.detail.column, e.detail.path), e.detail.change));
	}

	function onUnlinkTerm(e: CustomEvent<MmUnlinkTermDetail>) {
		const path = fieldPath(e.detail.column, e.detail.path);
		const term = fieldTerms(activeKey, path).find((t) => t.id === e.detail.term.id);
		if (term) unlinkTerm({ schema: activeKey, path, shown: e.detail.path }, term);
	}

	// Each link and unlink saves the field's whole term list at once and offers Undo, which reads the list as it is then so other changes in between survive
	async function linkTerm(field: TermsField, term: FieldTerm, announce = true) {
		const { schema, path, shown } = field;
		const ids = fieldTerms(schema, path).map((t) => t.id);
		if (ids.includes(term.id)) return true;
		termBusy = term.id;
		const ok = await setField(path, { glossary_term_ids: [...ids, term.id] }, schema);
		termBusy = null;
		if (ok && announce) {
			toast({
				tone: 'success',
				message: m.schema_field_term_linked_toast({ term: term.name, path: shown }),
				action: m.glossary_undo(),
				duration: 8000,
				onAction: () => unlinkTerm(field, term, false)
			});
		}
		return ok;
	}

	async function unlinkTerm(field: TermsField, term: FieldTerm, announce = true) {
		const { schema, path, shown } = field;
		const ids = fieldTerms(schema, path).map((t) => t.id);
		if (!ids.includes(term.id)) return true;
		termBusy = term.id;
		const ok = await setField(
			path,
			{ glossary_term_ids: ids.filter((id) => id !== term.id) },
			schema
		);
		termBusy = null;
		if (ok && announce) {
			toast({
				tone: 'success',
				message: m.schema_field_term_unlinked_toast({ term: term.name, path: shown }),
				action: m.glossary_undo(),
				duration: 8000,
				onAction: () => linkTerm(field, term, false)
			});
		}
		return ok;
	}

	async function confirmDelete() {
		const updated = { ...schemas };
		delete updated[activeKey];
		if (await saveSchemas(updated)) {
			activeKey = Object.keys(updated)[0] ?? '';
		}
	}
</script>

{#snippet notPeople()}
	{#if canSayNotPeople}
		{people?.rows_held ? m.schema_not_people_means() : ''}
		<mm-button
			size="sm"
			variant="secondary"
			data-not-people
			disabled={changingFact}
			onclick={() => setNotPeople(true)}
		>
			{m.schema_not_people()}
		</mm-button>
	{:else if canManageAssets}
		{m.schema_not_people_admin()}
	{/if}
{/snippet}

{#if mode !== 'view'}
	<form class="mm-stack mm-measure" style="--mm-gap: var(--space-4)" onsubmit={submit} novalidate>
		<mm-text-field
			label={m.schema_name_label()}
			value={draftName}
			error={nameError}
			placeholder={m.schema_name_placeholder()}
			autofocus
			onmm-input={(e: CustomEvent<{ value: string }>) => (draftName = e.detail.value)}
		></mm-text-field>
		<mm-textarea
			label={m.schema_content_label()}
			value={draftContent}
			error={contentError}
			rows={14}
			mono
			placeholder={m.schema_content_placeholder()}
			onmm-input={(e: CustomEvent<{ value: string }>) => (draftContent = e.detail.value)}
		></mm-textarea>
		<div class="mm-cluster">
			<mm-button type="submit" variant="primary" loading={saving}>
				{mode === 'add' ? m.asset_page_add_schema() : m.asset_page_save_schema()}
			</mm-button>
			<mm-button variant="ghost" disabled={saving} onclick={() => (mode = 'view')}>
				{m.common_cancel()}
			</mm-button>
		</div>
	</form>
{:else if keys.length === 0}
	<mm-empty-state
		heading={m.asset_page_schema_empty_heading()}
		description={canManageAssets
			? m.asset_page_schema_empty_body_manage()
			: m.asset_page_schema_empty_body()}
		seed={7}
	>
		{#if canManageAssets}
			<mm-button slot="action" variant="secondary" icon="add" onclick={startAdd}>
				{m.asset_page_add_schema()}
			</mm-button>
		{/if}
	</mm-empty-state>
{:else}
	<div class="mm-stack" style="--mm-gap: var(--space-4)">
		{#if keys.length > 1 || canManageAssets}
			<div class="mm-cluster mm-cluster--between">
				{#if keys.length > 1}
					<mm-segmented-control
						label={m.asset_page_schema_picker()}
						hide-label
						value={activeKey}
						onmm-change={(e: CustomEvent<{ value: string }>) => (activeKey = e.detail.value)}
					>
						{#each keys as k (k)}
							<mm-segment value={k}>{k}</mm-segment>
						{/each}
					</mm-segmented-control>
				{:else}
					<span></span>
				{/if}
				{#if canManageAssets}
					<div class="mm-cluster" style="--mm-gap: var(--space-2)">
						<mm-button variant="ghost" size="sm" icon="add" onclick={startAdd}>
							{m.asset_page_add_schema()}
						</mm-button>
						<mm-menu-button
							variant="ghost"
							size="sm"
							icon="more-horiz"
							icon-only
							label={m.asset_page_schema_more({ name: activeKey })}
						>
							<mm-menu onmm-select={onMore}>
								<mm-menu-item value="edit" icon="edit">{m.asset_page_edit_schema()}</mm-menu-item>
								<mm-menu-separator></mm-menu-separator>
								<mm-menu-item value="delete" icon="delete" danger>
									{m.asset_page_delete_schema()}
								</mm-menu-item>
							</mm-menu>
						</mm-menu-button>
					</div>
				{/if}
			</div>
		{/if}

		{#if parsed}
			{#if parsed.warnings.length > 0}
				<mm-callout tone="warning" heading={m.asset_page_schema_warnings_heading()}>
					<ul class="warnings">
						{#each parsed.warnings.slice(0, 3) as w, i (i)}
							<li>{w}</li>
						{/each}
					</ul>
				</mm-callout>
			{/if}

			{#if people?.not_at}
				<p class="note">
					{people.table
						? m.schema_not_people_partition({
								table: people.table,
								name: people.not_by ?? '',
								day: formatDate(people.not_at)
							})
						: people.not_by
							? m.schema_not_people_said_by({
									name: people.not_by,
									day: formatDate(people.not_at)
								})
							: m.schema_not_people_said({ day: formatDate(people.not_at) })}
					{#if canSayNotPeople && !people.table}
						<mm-button
							size="sm"
							variant="ghost"
							data-not-people
							disabled={changingFact}
							onclick={() => setNotPeople(false)}
						>
							{m.glossary_undo()}
						</mm-button>
					{/if}
				</p>
			{/if}

			{#if uncounted}
				<p class="note">
					{people?.columns
						? asset.held_by?.by === 'name'
							? m.schema_not_people_table_name()
							: m.schema_not_people_table()
						: uncounted.why === 'sensitive' && asset.held_by
							? HELD_BY[asset.held_by.by].table({ what: asset.held_by.what ?? '' })
							: UNCOUNTED[uncounted.why]({ pipeline: uncounted.pipeline })}
					{#if people?.columns}
						{@render notPeople()}
					{/if}
					{#if canViewPipelines && uncounted.why !== 'sensitive'}
						<a class="mm-link" href={resolve('/runs/[id]', { id: uncounted.pipeline_id })}>
							{m.schema_uncounted_pipeline()}
						</a>
					{/if}
				</p>
			{/if}

			{#if fewKnown}
				<p class="note">
					{m.schema_known_only({
						count: formatNumber(knownRows.length),
						total: formatNumber(columns.length)
					})}
					<mm-button size="sm" variant="ghost" onclick={() => (onlyKnown = !onlyKnown)}>
						{onlyKnown ? m.schema_known_only_all() : m.schema_known_only_these()}
					</mm-button>
				</p>
			{/if}

			{#key activeKey}
				<marmot-schema-outline
					label={m.asset_page_schema_label({ name: asset.name })}
					columns={shownColumns}
					source={parsed.source}
					editable={canManageAssets}
					empty-text={m.schema_no_fields_for({ name: activeKey })}
					onmm-field-change={onFieldChange}
					onmm-link-term={(e: CustomEvent<MmTermDetail>) =>
						(termsField = {
							schema: activeKey,
							path: fieldPath(e.detail.column, e.detail.path),
							shown: e.detail.path
						})}
					onmm-unlink-term={onUnlinkTerm}
					onmm-select-field={(e: CustomEvent<MmSelectFieldDetail>) => (openField = e.detail.path)}
					known={knownPaths}
					kept={keptPaths}
					{fixed}
					unsure={unplaced ? m.schema_personal_unsure() : ''}
					saving={savingMarks > 0}
				>
					{#each knownRows as [path, k] (path)}
						<span {...{ slot: `row:${path}` }}>
							<ColumnRowFacts column={path} known={k} {provider} />
						</span>
					{/each}
					{#if openKnown || leftOut || (isKey && pointedFrom.length)}
						<div slot="field" bind:this={factsPanel}>
							{#if leftOut}
								<p class="note">{m.schema_not_people_column()} {@render notPeople()}</p>
							{/if}
							{#key openField}
								<ColumnFactsPanel
									known={openKnown ?? NOTHING}
									{provider}
									{pointsTo}
									pointedFrom={isKey ? pointedFrom : []}
									keyEnforced={!!asset.table_facts?.key_enforced}
									canEdit={canManageAssets}
									busy={changingFact}
									onturnoff={(id) => changeFact('DELETE', id)}
									onundo={(id) => changeFact('PUT', id)}
								/>
							{/key}
						</div>
					{/if}
				</marmot-schema-outline>
			{/key}

			{#if parsed.rawText}
				<mm-disclosure summary={m.asset_page_schema_show_source()}>
					<mm-code-sample
						language="text"
						code={parsed.rawText}
						label={m.asset_page_schema_source_label({ name: activeKey })}
					></mm-code-sample>
				</mm-disclosure>
			{/if}

			{#if exampleText}
				<mm-disclosure summary={m.asset_page_schema_show_example()}>
					<mm-code-sample
						language="json"
						code={exampleText}
						label={m.asset_page_schema_example_label({ name: activeKey })}
					></mm-code-sample>
				</mm-disclosure>
			{/if}
		{/if}
	</div>
{/if}

{#if termsField}
	<FieldTermsDrawer
		path={termsField.shown}
		terms={termsFieldTerms}
		busy={termBusy}
		onLink={(t) => (termsField ? linkTerm(termsField, t) : Promise.resolve(false))}
		onUnlink={(t) => (termsField ? unlinkTerm(termsField, t) : Promise.resolve(false))}
		onClose={() => (termsField = null)}
	/>
{/if}

<mm-confirm-dialog
	bind:this={deleteDialog}
	heading={m.asset_page_delete_schema_heading({ name: activeKey })}
	body={m.schema_delete_confirm()}
	confirm-label={m.asset_page_delete_schema()}
	onmm-confirm={confirmDelete}
></mm-confirm-dialog>

<style>
	.note {
		margin: 0;
		color: var(--mm-text-2);
	}
	.warnings {
		margin: 0;
		padding-inline-start: var(--space-5);
	}
</style>
