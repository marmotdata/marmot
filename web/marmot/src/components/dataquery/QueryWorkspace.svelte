<script lang="ts">
	import { Room, squeezed } from '#lib/mm/room.svelte.ts';
	import { loadPluginIcons, pluginIcons, pluginLogo, sqlDialect } from '#lib/plugins/logo.ts';
	import { mrnShortName } from '#lib/mrn.ts';
	import { onMount, untrack } from 'svelte';
	import '@marmotdata/elements/split-pane.js';
	import '@marmotdata/elements/toolbar.js';
	import '@marmotdata/elements/sql-editor.js';
	import '@marmotdata/elements/results-grid.js';
	import '@marmotdata/elements/query-history.js';
	import '@marmotdata/elements/progress.js';
	import '@marmotdata/elements/visually-hidden.js';
	import type { MmSqlEditor, SqlError, SqlSchema } from '@marmotdata/elements/classes/sql-editor';
	import type { DataTableColumn } from '@marmotdata/elements/classes/data-table';
	import type { QueryHistoryItem } from '@marmotdata/elements/classes/query-history';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError, getErrorMessage, toasts } from '#lib/stores/toast.ts';
	import { formatDateTime, formatNumber } from '#lib/utils/format.ts';
	import { html } from 'lit';
	import '@marmotdata/elements/tag.js';
	import { holdsAtRoot, loadMyAccess, myAccess } from '#lib/iam/myAccess.ts';
	import {
		cancelQuery,
		listQueryHistory,
		listQuerySources,
		listQuerySourceTables,
		QueryRefusedError,
		SourceUnavailableError,
		requestQueryAccess,
		runQuery
	} from '#lib/dataquery/api.ts';
	import {
		assetRouteParams,
		durationMs,
		isRealTime,
		outcomeReason,
		qualifiedName
	} from '#lib/dataquery/format.ts';
	import type {
		QueryAssetContext,
		QueryRecord,
		QueryRefusal,
		QueryResult,
		QuerySource,
		QuerySourceTable
	} from '#lib/dataquery/types.ts';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { setPageDetail } from '#lib/assistant/pageContext.ts';
	import QueryDetail from './QueryDetail.svelte';
	import QueryEmptyState from './QueryEmptyState.svelte';
	import SavedQueries from './SavedQueries.svelte';
	import SourceExplorer from './SourceExplorer.svelte';

	// The icons the plugin list names, so a plugin the design system has no mark for still shows one
	void loadPluginIcons();

	let {
		initialSource = '',
		initialStatement = '',
		autoRun = false
	}: {
		initialSource?: string;
		initialStatement?: string;
		autoRun?: boolean;
	} = $props();

	type Tab = 'results' | 'tables' | 'history';

	// The server defaults to 1,000 rows and caps every query at 10,000, so there is no "No limit"
	const ROW_LIMITS = [10, 100, 1000, 10000];
	const SOURCE_PAGE = 200;
	const HISTORY_PAGE = 25;
	const EXPLORER_KEY = 'marmot.query.explorer';
	const PROGRESS_POLL_MS = 1000;

	let sources = $state<QuerySource[]>([]);
	let sourcesTotal = $state(0);
	let sourcesLoading = $state(true);
	let sourcesLoaded = $state(false);
	let sourcesError = $state('');

	let source = $state('');
	let statement = $state('');

	// Marmot, asked from this page, sees the source and the SQL in the editor
	$effect(() => {
		setPageDetail(
			page.url.pathname,
			statement.trim()
				? `Source: ${source || 'none chosen'}\nSQL in the editor:\n${statement}`
				: `Source: ${source || 'none chosen'}\nThe editor is empty.`
		);
	});

	let maxRows = $state(1000);
	let running = $state(false);
	let result = $state<QueryResult | null>(null);
	let denied = $state('');
	let refusal = $state<QueryRefusal | null>(null);
	// Lacking the permission itself is put right by a role, not by changing the query
	let needsAnalyst = $derived(refusal?.rule === 'permission');
	let accessRequested = $state(false);
	let requestingAccess = $state(false);
	let cancelled = $state(false);
	// The running query's audit record, found by polling the caller's running queries, so Cancel can name it and progress can count its rows
	let runningId = $state('');
	let rowsReceived = $state<number | null>(null);
	let runController: AbortController | null = null;
	let progressTimer: ReturnType<typeof setInterval> | undefined;
	let failure = $state('');
	let unreachable = $state('');
	// Why the source answers no queries and who can change that, in the server's words
	let unavailable = $state('');
	// The pipeline whose settings put that right, when this person may change them
	let settingsOf = $state('');
	// Marmot answered 503 because it is still loading plugins after a restart, which clears on its own
	let starting = $state(false);
	let sqlError = $state<SqlError | null>(null);
	let elapsedMs = $state(0);
	// The audit record of the last run, found from history when the run itself returned an error
	let recordId = $state('');
	let lastRun = '';
	let detailId = $state<string | null>(null);
	let editor = $state<MmSqlEditor>();

	let explorerOpen = $state(true);
	const phone = new Room(767, 0);
	// Beside the open Ask Marmot panel the list stands above the editor and only when asked for, which is no choice for later
	const beside = $derived(!phone.current && squeezed(767));
	let explorerBeside = $state(false);
	const explorerShown = $derived(!phone.current && (beside ? explorerBeside : explorerOpen));
	// The pane has one size for both ways the list can stand, so each way's own is kept here
	let explorerWidth = $state(Number(readStored('marmot.query.explorer-width')) || 336);
	let explorerHeight = $state(240);
	// Once shown the list is only hidden, so what is typed and opened in it stays
	let explorerUsed = $state(false);
	$effect.pre(() => {
		if (explorerShown) explorerUsed = true;
	});
	// Below these toolbar widths (in rem, so a narrow pane beside a blade counts and not only a narrow viewport) the toolbar drops the shortcut hint and the Format SQL text, then the Run query text, so the row limit and run controls keep one line
	const COMPACT_BELOW = 36;
	const TIGHT_BELOW = 23;
	// Each mode turns off only this far above where it turns on, which is wider than any scrollbar, so a scrollbar that a mode change brings or removes cannot flip it back
	const TOOLBAR_HYSTERESIS = 2;
	let toolbarCompact = $state(false);
	let toolbarTight = $state(false);
	let toolbarEl = $state<HTMLElement>();
	let tab = $state<Tab>('results');
	let outputHeight = $state(0);

	let recent = $state<QueryRecord[]>([]);
	let recentTotal = $state(0);
	let starters = $state<QuerySourceTable[]>([]);
	let startersRequest = 0;
	// A sample statement the workspace filled in itself, which it may replace when the source changes; anything typed, opened or passed in the URL is left alone
	let autoFilled = '';

	// Completion metadata per source, filled as the explorer loads tables and columns
	let schemas = $state<Record<string, SqlSchema>>({});

	let current = $derived(sources.find((s) => s.name === source));
	let editorSchema = $derived(schemas[source] ?? {});
	let defaultSchema = $derived(mostCommonPrefix(Object.keys(editorSchema)));
	let canViewAudit = $derived(holdsAtRoot($myAccess, 'access:view'));
	let canRun = $derived(!!source && statement.trim().length > 0 && !running);
	let context = $derived(result?.context ?? []);
	let gridHeight = $derived(Math.max(200, outputHeight - 130));
	let providers = $derived(
		new Map(sources.map((s) => [s.name, pluginLogo(s.plugin_id, $pluginIcons[s.plugin_id])]))
	);
	let history = $derived<QueryHistoryItem[]>(
		recent.map((q) => ({
			id: q.id,
			sql: q.statement,
			status:
				q.decision === 'denied'
					? 'denied'
					: q.status === 'completed'
						? 'succeeded'
						: q.status === 'failed'
							? 'failed'
							: q.status === 'cancelled'
								? 'cancelled'
								: 'running',
			source: { name: q.source_name, provider: providers.get(q.source_name) ?? '' },
			rows: q.rows_returned ?? null,
			durationMs: durationMs(q) ?? null,
			startedAt: q.started_at,
			reason: outcomeReason(q) || undefined
		}))
	);

	const tableColumns: DataTableColumn<QueryAssetContext>[] = [
		{
			key: 'name',
			header: m.dataquery_tables_col_table(),
			width: 260,
			value: (r) => r.name || r.mrn,
			href: (r) => {
				const route = r.asset_id ? assetRouteParams(r.mrn) : null;
				return route ? resolve('/discover/[type]/[service]/[name]', route) : undefined;
			}
		},
		{
			key: 'owners',
			header: m.dataquery_tables_col_owner(),
			width: 190,
			value: (r) => (r.owners ?? []).join(', '),
			empty: m.dataquery_tables_no_owner()
		},
		{ key: 'row_count', header: m.dataquery_tables_col_rows(), type: 'number', width: 110 },
		{
			key: 'columns_read',
			header: m.dataquery_tables_col_columns_read(),
			type: 'number',
			width: 120
		},
		{
			key: 'personal_data',
			header: m.dataquery_tables_col_personal_data(),
			minWidth: 200,
			value: (r) => (r.personal_data?.length ? r.personal_data : null),
			empty: m.dataquery_tables_none(),
			// Columns the query returned come first; the rest are named as not read, so the cell says what left the source
			render: (r) => {
				const read = (r.personal_data ?? []).filter((c) => c.read).map((c) => c.name);
				const unread = (r.personal_data ?? []).filter((c) => !c.read).map((c) => c.name);
				const parts = [
					read.join(', '),
					unread.length ? m.dataquery_tables_not_read({ columns: unread.join(', ') }) : ''
				]
					.filter(Boolean)
					.join(', ');
				return html`<span class="mm-cluster" style="flex-wrap:nowrap"
					><mm-tag variant="pii"></mm-tag
					><mm-text variant="dense" tone="secondary">${parts}</mm-text></span
				>`;
			}
		},
		{
			key: 'certified',
			header: m.dataquery_tables_col_certified(),
			width: 120,
			render: (r) =>
				r.certified
					? html`<mm-tag variant="certified"></mm-tag>`
					: html`<mm-text variant="dense" tone="secondary"
							>${m.dataquery_tables_not_certified()}</mm-text
						>`
		},
		{
			key: 'last_sync_at',
			header: m.dataquery_tables_col_refreshed(),
			type: 'date',
			width: 170,
			value: (r) => (isRealTime(r.last_sync_at) ? r.last_sync_at : null),
			empty: m.dataquery_query_never_synced()
		}
	];

	function mostCommonPrefix(names: string[]): string {
		const counts: Record<string, number> = {};
		for (const name of names) {
			const prefix = name.split('.').slice(0, -1).join('.');
			if (prefix) counts[prefix] = (counts[prefix] ?? 0) + 1;
		}
		return Object.entries(counts).sort((a, b) => b[1] - a[1])[0]?.[0] ?? '';
	}

	function readStored(key: string): string | null {
		try {
			return localStorage.getItem(key);
		} catch {
			return null;
		}
	}

	function store(key: string, value: string) {
		try {
			localStorage.setItem(key, value);
		} catch {
			// A private window or blocked storage only loses the remembered layout
		}
	}

	async function loadSources(append = false) {
		sourcesLoading = true;
		sourcesError = '';
		try {
			const data = await listQuerySources({
				limit: SOURCE_PAGE,
				offset: append ? sources.length : 0
			});
			sources = append ? [...sources, ...data.sources] : data.sources;
			sourcesTotal = data.total;
		} catch (e) {
			sourcesError = getErrorMessage(e);
		} finally {
			sourcesLoading = false;
			sourcesLoaded = true;
		}
	}

	async function loadRecent(limit = Math.max(recent.length, HISTORY_PAGE)) {
		try {
			const data = await listQueryHistory({ mine: true, limit });
			recent = data.queries;
			recentTotal = data.total;
		} catch {
			recent = [];
		}
	}

	async function loadStarters(name: string) {
		const id = ++startersRequest;
		starters = [];
		if (!name) return;
		try {
			const tables = await listQuerySourceTables(name, { limit: 6 });
			if (id !== startersRequest) return;
			addTables(name, tables);
			starters = tables.filter((t) => t.sample_statement);
			const preview = starters[0]?.sample_statement ?? '';
			if (preview && (statement.trim() === '' || statement === autoFilled))
				setStatement(preview, true);
		} catch {
			// Starters are a convenience; the workspace works without them
		}
	}

	function addTables(name: string, tables: QuerySourceTable[]) {
		const next = { ...schemas[name] };
		for (const t of tables) next[qualifiedName(t)] ??= [];
		schemas = { ...schemas, [name]: next };
	}

	function addColumns(name: string, table: QuerySourceTable, columns: { name: string }[]) {
		schemas = {
			...schemas,
			[name]: { ...schemas[name], [qualifiedName(table)]: columns.map((c) => c.name) }
		};
	}

	function selectSource(name: string) {
		if (name === source) return;
		source = name;
		loadStarters(name);
	}

	function setStatement(text: string, sample = false) {
		statement = text;
		autoFilled = sample ? text : '';
		sqlError = null;
	}

	function clearOutcome() {
		result = null;
		denied = '';
		refusal = null;
		accessRequested = false;
		cancelled = false;
		failure = '';
		unreachable = '';
		unavailable = '';
		settingsOf = '';
		starting = false;
		sqlError = null;
		recordId = '';
	}

	// Explorer picks drop the name at the caret, the way schema trees in desktop SQL tools do
	function insertAtCaret(text: string) {
		const view = editor?.view;
		if (!view) {
			statement += text;
			return;
		}
		view.dispatch(view.state.replaceSelection(text));
		view.focus();
	}

	// A sample query only fills the editor; nothing runs until Run query or the shortcut
	function openStatement(name: string, text: string, andRun = false) {
		selectSource(name);
		setStatement(text);
		tab = 'results';
		editor?.focus();
		if (andRun) run(text);
	}

	// The error names the failing position when the source reports one, so the editor can underline it
	function errorPosition(message: string, text: string): SqlError | null {
		const lineCol = message.match(/line (\d+),? (?:column|col) (\d+)/i);
		if (lineCol) return { line: +lineCol[1], column: +lineCol[2], message };
		const offset = message.match(/(?:at character|position) (\d+)/i);
		if (!offset) return null;
		const before = text.slice(0, Math.max(0, +offset[1] - 1)).split('\n');
		return { line: before.length, column: before[before.length - 1].length + 1, message };
	}

	// The API prefixes refusals and failures with the error kind, which the callout heading already says
	function stripKind(message: string): string {
		return message.replace(/^(query denied by policy|query failed|invalid input):\s*/i, '');
	}

	// Denial reasons name tables by MRN; the last segment is the name people know
	function readableReason(message: string): string {
		return stripKind(message).replace(/mrn:\/\/\S+/g, (mrn) => mrnShortName(mrn) || mrn);
	}

	async function run(text = statement) {
		if (!source || text.trim().length === 0 || running) return;
		running = true;
		clearOutcome();
		tab = 'results';
		lastRun = text;
		const started = performance.now();
		const controller = new AbortController();
		runController = controller;
		watchProgress(source, text);
		try {
			result = await runQuery({ source, statement: text, max_rows: maxRows }, controller.signal);
			recordId = result.query_id;
		} catch (e) {
			const message = getErrorMessage(e);
			if (e instanceof QueryRefusedError) {
				refusal = e.refusal;
				denied = readableReason(e.refusal.reason || message);
				recordId = e.refusal.query_id ?? '';
			} else if (e instanceof SourceUnavailableError) {
				unavailable = readableReason(message);
				settingsOf = e.pipelineId ?? '';
			} else if (controller.signal.aborted || (e instanceof ApiError && e.status === 409))
				cancelled = true;
			else if (e instanceof ApiError && e.status === 403) denied = readableReason(message);
			else if (e instanceof ApiError && e.status === 400) {
				failure = stripKind(message);
				sqlError = errorPosition(failure, text);
			} else if (e instanceof ApiError && e.status === 503) starting = true;
			else unreachable = message;
		} finally {
			stopProgress();
			runController = null;
			elapsedMs = Math.round(performance.now() - started);
			running = false;
		}
		if (cancelled && runningId) recordId = runningId;
		runningId = '';
		// The cancelled record is only marked once the server notices the hang-up, so history waits a moment for it
		if (cancelled) await new Promise((r) => setTimeout(r, 300));
		await loadRecent();
		if (!result && !recordId && recent[0]?.statement === lastRun) recordId = recent[0].id;
	}

	// The run request only answers when the query ends, so its record is found among the caller's running queries to count rows and to cancel by id
	function watchProgress(name: string, text: string) {
		stopProgress();
		runningId = '';
		rowsReceived = null;
		progressTimer = setInterval(async () => {
			try {
				const data = await listQueryHistory({
					mine: true,
					status: 'running',
					source: name,
					limit: 5
				});
				if (!running) return;
				const q = data.queries.find((r) => r.statement === text);
				if (!q) return;
				runningId = q.id;
				if (q.rows_returned != null) rowsReceived = q.rows_returned;
			} catch {
				// Progress is a nicety; the run itself reports how it ended
			}
		}, PROGRESS_POLL_MS);
	}

	function stopProgress() {
		clearInterval(progressTimer);
		progressTimer = undefined;
	}

	// Cancelling asks the replica running the query to stop it and hangs up, which stops it wherever it runs
	async function cancel() {
		const id = runningId;
		if (id) await cancelQuery(id).catch(() => {});
		runController?.abort();
	}

	async function requestAccess() {
		if (!refusal) return;
		requestingAccess = true;
		try {
			const req = await requestQueryAccess(
				refusal.query_id ? { query_id: refusal.query_id } : { source: refusal.source }
			);
			accessRequested = true;
			if (req.repeat) toasts.info(m.dataquery_access_request_repeat());
			else if (req.notified > 0) toasts.success(m.dataquery_access_request_sent());
			else toasts.info(m.dataquery_access_request_recorded());
		} catch (e) {
			toasts.error(getErrorMessage(e));
		} finally {
			requestingAccess = false;
		}
	}

	function onWindowKeydown(e: KeyboardEvent) {
		if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'b') {
			e.preventDefault();
			toggleExplorer();
		}
	}

	function toggleExplorer() {
		if (beside) {
			explorerBeside = !explorerBeside;
			return;
		}
		explorerOpen = !explorerOpen;
		store(EXPLORER_KEY, explorerOpen ? '1' : '0');
	}

	$effect(() => {
		const bar = toolbarEl;
		if (!bar) return;
		// A wrapped toolbar is taller, which can bring in the pane's scrollbar and narrow the toolbar, so without the hysteresis the modes would flip on every frame at the threshold
		const mode = (on: boolean, width: number, below: number) =>
			width < below ? true : width >= below + TOOLBAR_HYSTERESIS ? false : on;
		let last = 0;
		const check = () => {
			const rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
			const width = bar.getBoundingClientRect().width / rem;
			// No scrollbar moves it this far, so the layout around it changed, such as the list leaving its side, and the modes start afresh
			const moved = Math.abs(width - last) >= TOOLBAR_HYSTERESIS;
			last = width;
			toolbarCompact = mode(!moved && toolbarCompact, width, COMPACT_BELOW);
			toolbarTight = mode(!moved && toolbarTight, width, TIGHT_BELOW);
		};
		const ro = new ResizeObserver(check);
		ro.observe(bar);
		// Untracked, or reading the modes would rerun this effect on every switch
		untrack(check);
		return () => ro.disconnect();
	});

	onMount(() => {
		explorerOpen = readStored(EXPLORER_KEY) !== '0';
		if (initialStatement) setStatement(initialStatement);
		loadMyAccess();
		const listed = loadSources();
		loadRecent().then(async () => {
			let name = initialSource || recent.find((q) => q.decision === 'allowed')?.source_name || '';
			if (!name) {
				await listed;
				// Nothing to choose between, and the person may have chosen while the list loaded
				if (!source && sources.length === 1) name = sources[0].name;
			}
			if (name) selectSource(name);
			if (autoRun && initialStatement) run(initialStatement);
		});
		return () => {
			stopProgress();
		};
	});
</script>

<svelte:window onkeydown={onWindowKeydown} />

{#snippet callout(heading: string, body: string, next: string, retry: boolean, urgent: boolean)}
	<div class="pad mm-stack">
		<mm-callout tone="danger" {heading} {urgent}>
			<span class="reason">{body}</span>
			{next}
			{#if retry}
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					icon="refresh"
					onclick={() => run(lastRun)}
				>
					{m.dataquery_workspace_run_again()}
				</mm-button>
			{/if}
			{#if recordId}
				<mm-button
					slot="actions"
					size="sm"
					variant="ghost"
					icon="receipt-long"
					onclick={() => (detailId = recordId)}
				>
					{m.dataquery_workspace_open_details()}
				</mm-button>
			{/if}
		</mm-callout>
	</div>
{/snippet}

{#snippet resultsPanel()}
	{#if running}
		<div class="pad">
			{#if rowsReceived !== null && rowsReceived > 0}
				<mm-progress
					label={m.dataquery_workspace_rows_received()}
					value={rowsReceived}
					max={maxRows}
					unit={m.dataquery_workspace_rows_unit()}
					class="progress"
				></mm-progress>
			{:else}
				<mm-progress label={m.dataquery_workspace_running_label()} indeterminate class="progress"
				></mm-progress>
			{/if}
		</div>
	{:else if refusal}
		<div class="pad mm-stack">
			<mm-callout
				tone="danger"
				urgent
				heading={refusal.rule === 'permission' && refusal.permission
					? m.dataquery_workspace_denied_permission_heading()
					: m.dataquery_workspace_denied_heading()}
			>
				{#if needsAnalyst}
					{m.dataquery_workspace_denied_analyst()}
				{:else}
					<span class="reason">{denied}</span>
					{refusal.needed
						? m.dataquery_workspace_denied_ask({ needed: refusal.needed })
						: m.dataquery_workspace_denied_next()}
				{/if}
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					icon="vpn-key"
					loading={requestingAccess}
					disabled={accessRequested}
					onclick={requestAccess}
				>
					{accessRequested
						? m.dataquery_workspace_access_requested()
						: m.dataquery_workspace_request_access()}
				</mm-button>
				{#if refusal.query_id && canViewAudit}
					<mm-button
						slot="actions"
						size="sm"
						variant="ghost"
						icon="policy"
						href={`${resolve('/query-audit')}?id=${encodeURIComponent(refusal.query_id)}`}
					>
						{m.dataquery_workspace_view_in_audit()}
					</mm-button>
				{:else if recordId}
					<mm-button
						slot="actions"
						size="sm"
						variant="ghost"
						icon="receipt-long"
						onclick={() => (detailId = recordId)}
					>
						{m.dataquery_workspace_open_details()}
					</mm-button>
				{/if}
			</mm-callout>
			<!-- The callout already says why; the details add only what it does not -->
			<mm-description-list layout="inline-grid" columns={3}>
				{#if refusal.policy}
					<mm-description term={m.dataquery_refusal_policy()}>{refusal.policy}</mm-description>
				{/if}
				<mm-description term={m.dataquery_refusal_roles()}>
					{refusal.roles.length > 0 ? refusal.roles.join(', ') : m.dataquery_refusal_no_roles()}
				</mm-description>
				{#if refusal.query_id}
					<mm-description term={m.dataquery_detail_query_id()} mono>
						{refusal.query_id}
					</mm-description>
				{/if}
				<mm-description term={m.dataquery_refusal_decided()}>
					{formatDateTime(refusal.decided_at)}
				</mm-description>
			</mm-description-list>
		</div>
	{:else if cancelled}
		<div class="pad">
			<mm-callout tone="info" heading={m.dataquery_workspace_cancelled_heading()}>
				{m.dataquery_workspace_cancelled_body()}
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					icon="refresh"
					onclick={() => run(lastRun)}
				>
					{m.dataquery_workspace_run_again()}
				</mm-button>
			</mm-callout>
		</div>
	{:else if denied}
		{@render callout(
			m.dataquery_workspace_denied_heading(),
			denied,
			m.dataquery_workspace_denied_next(),
			false,
			true
		)}
	{:else if unavailable}
		<div class="pad mm-stack">
			<mm-callout tone="danger" heading={m.dataquery_workspace_unavailable_heading({ source })}>
				<span class="reason">{unavailable}</span>
				{#if settingsOf}
					<mm-button
						slot="actions"
						size="sm"
						variant="secondary"
						icon="settings"
						href={resolve('/pipelines/[id]/edit', { id: settingsOf })}
					>
						{m.dataquery_workspace_unavailable_settings()}
					</mm-button>
				{/if}
			</mm-callout>
		</div>
	{:else if failure}
		{@render callout(
			m.dataquery_workspace_failed_heading({ source }),
			failure,
			m.dataquery_workspace_failed_next(),
			false,
			false
		)}
	{:else if starting}
		{@render callout(
			m.dataquery_workspace_starting_heading(),
			'',
			m.dataquery_workspace_starting_next(),
			true,
			false
		)}
	{:else if unreachable}
		{@render callout(
			m.dataquery_workspace_error_heading({ source }),
			unreachable,
			m.dataquery_workspace_error_next(),
			true,
			false
		)}
	{:else if result && result.columns.length === 0}
		<div class="pad">
			<mm-empty-state compact heading={m.dataquery_console_no_columns()}></mm-empty-state>
		</div>
	{:else if result}
		<mm-results-grid
			label={m.dataquery_workspace_tab_results()}
			filename="{source}-{result.query_id.slice(0, 8)}"
			columns={result.columns}
			rows={result.rows}
			duration={elapsedMs}
			truncated={result.truncated}
			style="--mm-results-grid-height: {gridHeight}px"
		>
			<mm-button
				slot="actions"
				size="sm"
				variant="ghost"
				icon="receipt-long"
				onclick={() => (detailId = result?.query_id ?? null)}
			>
				{m.dataquery_workspace_open_details()}
			</mm-button>
		</mm-results-grid>
	{:else}
		<div class="pad mm-stack">
			<mm-empty-state
				compact
				heading={m.dataquery_workspace_results_empty_heading()}
				description={m.dataquery_workspace_results_empty_body()}
			></mm-empty-state>
			{#if starters.length > 0}
				<section class="mm-stack starters">
					<mm-heading level={2} variant="panel-title">
						{m.dataquery_workspace_starters({ source })}
					</mm-heading>
					<mm-list dense aria-label={m.dataquery_workspace_starters({ source })}>
						{#each starters as table (table.mrn)}
							<mm-list-item
								interactive
								secondary={table.description || m.dataquery_workspace_preview_rows()}
								onmm-activate={() => openStatement(source, table.sample_statement ?? '')}
							>
								<mm-icon slot="start" name={table.type === 'View' ? 'visibility' : 'table'}
								></mm-icon>
								{table.name}
							</mm-list-item>
						{/each}
					</mm-list>
				</section>
			{/if}
		</div>
	{/if}
{/snippet}

{#snippet workspace()}
	<div class="main">
		<mm-visually-hidden><mm-heading level={1}>{m.nav_query()}</mm-heading></mm-visually-hidden>
		<mm-toolbar
			label={m.dataquery_workspace_toolbar_label()}
			class="toolbar"
			class:compact={toolbarCompact}
			bind:this={toolbarEl}
		>
			{#if !phone.current}
				<mm-button
					variant="ghost"
					icon={explorerShown ? 'left-panel-close' : 'left-panel-open'}
					label={m.dataquery_workspace_toggle_explorer()}
					pressed={explorerShown ? 'true' : 'false'}
					onclick={toggleExplorer}
				></mm-button>
			{/if}
			<mm-select
				label={m.dataquery_query_col_source()}
				hide-label
				value={source}
				onmm-change={(e: CustomEvent<{ value: string }>) => selectSource(e.detail.value)}
				class="source-select"
			>
				{#if source && !current}
					<mm-option value={source}>{source}</mm-option>
				{/if}
				{#each sources as s (s.id)}
					<mm-option value={s.name} provider={providers.get(s.name) ?? ''}>{s.name}</mm-option>
				{/each}
			</mm-select>
			<mm-status-pill status="neutral" icon="lock" title={m.dataquery_workspace_read_only_hint()}>
				{m.dataquery_console_read_only()}
			</mm-status-pill>
			<!-- The row limit and run controls share the end slot, so they move to the next line as one group and stay right-aligned there -->
			<span slot="end" class="run-group">
				<mm-select
					label={m.dataquery_console_row_limit()}
					hide-label
					value={String(maxRows)}
					onmm-change={(e: CustomEvent<{ value: string }>) => (maxRows = Number(e.detail.value))}
					class="limit-select"
				>
					{#each ROW_LIMITS as limit (limit)}
						<mm-option value={String(limit)}>
							{m.dataquery_console_rows({ count: formatNumber(limit) })}
						</mm-option>
					{/each}
				</mm-select>
				<span class="run-actions">
					{#if running}
						<mm-button variant="secondary" icon="stop" onclick={cancel}>
							{m.dataquery_workspace_cancel()}
						</mm-button>
						<mm-button variant="primary" loading>{m.dataquery_workspace_running()}</mm-button>
					{:else}
						{#if toolbarCompact}
							<mm-button
								variant="ghost"
								icon="data-object"
								label={m.dataquery_workspace_format()}
								onclick={() => editor?.format()}
							></mm-button>
						{:else}
							<mm-button variant="ghost" icon="data-object" onclick={() => editor?.format()}>
								{m.dataquery_workspace_format()}
							</mm-button>
							<mm-kbd keys="mod+enter" label={m.dataquery_workspace_run_shortcut()}></mm-kbd>
						{/if}
						{#if toolbarTight}
							<mm-button
								variant="primary"
								icon="play-arrow"
								label={m.dataquery_workspace_run()}
								disabled={!canRun}
								onclick={() => editor?.run()}
							></mm-button>
						{:else}
							<mm-button
								variant="primary"
								icon="play-arrow"
								disabled={!canRun}
								onclick={() => editor?.run()}
							>
								{m.dataquery_workspace_run()}
							</mm-button>
						{/if}
					{/if}
				</span>
			</span>
		</mm-toolbar>
		<mm-sql-editor
			bind:this={editor}
			label={m.dataquery_console_editor_label()}
			placeholder={m.dataquery_console_placeholder()}
			dialect={sqlDialect(current?.plugin_id)}
			default-schema={defaultSchema}
			hide-shortcut
			schema={editorSchema}
			value={statement}
			error={sqlError}
			onmm-input={(e: CustomEvent<{ value: string }>) => {
				statement = e.detail.value;
				sqlError = null;
			}}
			onmm-run={(e: CustomEvent<{ sql: string }>) => run(e.detail.sql)}
			style="--mm-code-editor-height: 300px"
		></mm-sql-editor>
		<div class="output" bind:clientHeight={outputHeight}>
			<mm-tabs
				label={m.dataquery_workspace_output_label()}
				value={tab}
				onmm-tab-change={(e: CustomEvent<{ value: string }>) => (tab = e.detail.value as Tab)}
			>
				<mm-tab value="results" icon="table-rows">{m.dataquery_workspace_tab_results()}</mm-tab>
				<mm-tab value="tables" icon="table" count={result ? context.length : undefined}>
					{m.dataquery_workspace_tab_context()}
				</mm-tab>
				<mm-tab value="history" icon="history" count={recentTotal || undefined}>
					{m.dataquery_workspace_tab_history()}
				</mm-tab>
				<mm-tab-panel value="results">{@render resultsPanel()}</mm-tab-panel>
				<mm-tab-panel value="tables">
					<div class="pad">
						<mm-data-table
							label={m.dataquery_workspace_tab_context()}
							density="compact"
							columns={tableColumns}
							rows={context}
							empty-heading={m.dataquery_workspace_tables_empty_heading()}
							empty-text={result
								? m.dataquery_console_context_empty()
								: m.dataquery_workspace_tables_empty_body()}
						></mm-data-table>
					</div>
				</mm-tab-panel>
				<mm-tab-panel value="history">
					<div class="pad mm-stack">
						<SavedQueries {source} {statement} {providers} onOpen={openStatement} />
						<mm-query-history
							label={m.dataquery_workspace_recent()}
							queries={history}
							onmm-open-query={(e: CustomEvent<{ query: QueryHistoryItem }>) => {
								const q = recent.find((r) => r.id === e.detail.query.id);
								if (q) openStatement(q.source_name, q.statement);
							}}
							onmm-run={(e: CustomEvent<{ query: QueryHistoryItem }>) => {
								const q = recent.find((r) => r.id === e.detail.query.id);
								if (q) openStatement(q.source_name, q.statement, true);
							}}
						></mm-query-history>
						{#if recent.length < recentTotal}
							<div>
								<mm-button
									size="sm"
									variant="secondary"
									onclick={() => loadRecent(recent.length + HISTORY_PAGE)}
								>
									{m.dataquery_workspace_history_more()}
								</mm-button>
							</div>
						{/if}
					</div>
				</mm-tab-panel>
			</mm-tabs>
		</div>
	</div>
{/snippet}

{#if sourcesLoaded && !sourcesError && sourcesTotal === 0}
	<QueryEmptyState />
{:else if sourcesLoaded}
	<mm-split-pane
		label={m.dataquery_workspace_resize_explorer()}
		orientation={beside ? 'vertical' : 'horizontal'}
		default-position={beside ? 240 : 336}
		position={beside ? explorerHeight : explorerWidth}
		min-start={beside ? 160 : 240}
		storage-key={beside ? '' : 'marmot.query.explorer-width'}
		class={['fill', beside && 'stacked', !explorerShown && 'alone']}
		onmm-resize={(e: CustomEvent<{ position: number }>) => {
			if (beside) explorerHeight = e.detail.position;
			else explorerWidth = e.detail.position;
		}}
	>
		{#if explorerUsed}
			<div slot="start" class="fill">
				<SourceExplorer
					{sources}
					total={sourcesTotal}
					loading={sourcesLoading && sources.length === 0}
					error={sourcesError}
					active={source}
					onMore={() => loadSources(true)}
					onRetry={() => loadSources()}
					onSelect={selectSource}
					onInsert={insertAtCaret}
					onSample={(name, text) => openStatement(name, text)}
					onTables={addTables}
					onColumns={addColumns}
				/>
			</div>
		{/if}
		<div slot="end" class="fill">{@render workspace()}</div>
	</mm-split-pane>
{/if}

{#if detailId}
	<QueryDetail queryId={detailId} onClose={() => (detailId = null)} onOpen={openStatement} />
{/if}

<style>
	.alone::part(start),
	.alone::part(separator) {
		display: none;
	}
	.alone::part(end) {
		grid-area: 1 / 1 / -1 / -1;
	}
	.fill {
		display: block;
		block-size: 100%;
		min-block-size: 0;
	}
	/* The pane measures itself only when its size changes, so turning it has to change its height */
	.stacked {
		block-size: calc(100% - 1px);
	}

	.main {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		/* The hidden heading is out of flow, so the output is the third row; it must be the 1fr one or the results grid, sized from it, grows it a frame at a time */
		grid-template-rows: auto auto minmax(0, 1fr);
		block-size: 100%;
		min-inline-size: 0;
	}

	.toolbar {
		padding: var(--space-3) var(--space-5);
	}

	/* The source controls keep their content width and the run controls sit at the end of the line, or of their own line once wrapped */
	.toolbar::part(start) {
		flex: 0 1 auto;
	}

	/* The source select gives up width before anything wraps, down to a width that still shows a source name */
	.source-select {
		flex: 1 1 14rem;
		min-inline-size: 10rem;
		max-inline-size: 14rem;
	}

	/* In a narrow toolbar the source select gives up width before the explorer toggle wraps away from it */
	.toolbar.compact {
		padding-inline: var(--space-4);
	}

	.compact .source-select {
		flex-basis: 10rem;
	}

	/* The toolbar moves the whole group to its own line before it wraps inside, and the compact modes keep the group narrower than any pane wide enough to show the editor, so the inner wrap is only a last resort */
	.run-group {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		align-items: center;
		gap: var(--space-2);
		min-inline-size: 0;
	}

	.limit-select {
		inline-size: 8.5rem;
	}

	.run-actions {
		display: flex;
		align-items: center;
		gap: var(--space-2);
	}

	.output {
		min-block-size: 0;
		overflow: auto;
	}

	.pad {
		--mm-gap: var(--space-4);
		padding: var(--space-4) var(--space-5);
	}

	.progress {
		max-inline-size: 28rem;
	}

	.reason {
		display: block;
		margin-block-end: var(--space-1);
		overflow-wrap: anywhere;
	}

	.starters {
		--mm-gap: var(--space-2);
		max-inline-size: 40rem;
	}

	@container (max-width: 767px) {
		.toolbar {
			padding: var(--space-3) var(--space-4);
		}
	}
</style>
