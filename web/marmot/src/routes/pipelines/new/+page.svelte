<script lang="ts">
	import { pluginLogo } from '#lib/plugins/logo.ts';
	import '@marmotdata/elements/stepper.js';
	import '@marmotdata/elements/filter-pill.js';
	import { onDestroy, onMount, tick } from 'svelte';
	import { goto, replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { get } from 'svelte/store';
	import { Cron } from 'croner';
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { encryptionConfigured } from '#lib/stores/encryption.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { formatNumber } from '#lib/utils/format.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { Owner } from '#lib/dataproducts/types.ts';
	import QueryAccessSection from '#components/dataquery/QueryAccessSection.svelte';
	import ConfigFields from '#components/runs/ConfigFields.svelte';
	import ConnectionTestCallout from '#components/runs/ConnectionTestCallout.svelte';
	import PipelineDetailsFields from '#components/runs/PipelineDetailsFields.svelte';
	import PluginSummary from '#components/runs/PluginSummary.svelte';
	import ScheduleFields from '#components/runs/ScheduleFields.svelte';
	import AllowanceConfirm from '#components/runs/AllowanceConfirm.svelte';
	import { AllowanceGate } from '#components/runs/allowanceGate.svelte.ts';
	import TierBadge from '#components/settings/plugins/TierBadge.svelte';
	import { communityOwner, isCommunityId, listCommunity } from '#lib/plugins/community.ts';
	import { installPlugin, PluginInstallForbiddenError } from '#lib/plugins/api.ts';
	import {
		AWS_PLUGINS,
		CERTIFICATE_FIELD,
		certificateField,
		TrustedHere,
		cleanConfigForSubmit,
		unshownErrors,
		detectSourceType,
		formatList,
		initializeConfigDefaults,
		isInstalled,
		testConnection,
		type ConfigObject,
		type ConnectionTestResult,
		type Pipeline,
		type PluginInfo
	} from '#components/runs/pipeline.ts';
	import { freeName, readLink } from '#components/runs/link.ts';

	type Step = 'plugin' | 'basics' | 'configure' | 'schedule';
	const STEPS: Step[] = ['plugin', 'basics', 'configure', 'schedule'];

	interface NewConfig extends ConfigObject {
		tags?: string[];
		external_links?: { name: string; url: string }[];
		filter?: { include?: string[]; exclude?: string[] };
	}

	setCrumbs([
		{ label: m.runs_heading(), href: resolve('/runs') },
		{ label: m.pipelines_new_pipeline() }
	]);

	// Creating a pipeline is the stepper's four steps; the stepper names each step and shows what the finished ones chose
	let step = $state<Step>('plugin');
	let stepContent = $state<HTMLDivElement>();
	let shownStep: Step | null = null;

	// A new step replaces the controls that had focus, so focus would fall to the page; move it to the step's first field instead, the way a new page would start
	$effect(() => {
		const current = step;
		if (shownStep !== null && shownStep !== current) {
			tick().then(() => {
				const first = stepContent?.querySelector<HTMLElement>(
					'mm-search-field, mm-text-field, mm-textarea, mm-select, mm-combobox, mm-multiselect, mm-switch, mm-cron-field, mm-list, mm-checkbox, input, select, textarea, mm-button, button'
				);
				first?.focus();
			});
		}
		shownStep = current;
	});
	let plugins = $state<PluginInfo[]>([]);
	let existing = $state<Pipeline[]>([]);
	let loadingPlugins = $state(true);
	let pluginsStillLoading = $state(false);
	let pluginPollTimer: ReturnType<typeof setTimeout> | null = null;
	let pluginSearch = $state('');
	let queryOnly = $state(false);

	let selectedPluginId = $state('');
	// Picking a plugin that isn't installed yet installs it, since its settings form comes from the plugin itself
	let installingId = $state('');
	let installError = $state('');
	let installForbidden = $state(false);
	// The plugin's name until the person or a link gives another
	let givenName = $state<string | null>(null);
	let name = $derived(
		givenName ??
			(selectedPluginId
				? freeName(
						selectedPluginId,
						existing.map((p) => p.name)
					)
				: '')
	);
	let nameError = $state('');
	let description = $state('');
	let owner = $state<Owner | null>(null);
	let config = $state<NewConfig>({
		tags: [],
		external_links: [],
		filter: { include: [], exclude: [] }
	});
	let queryEnabled = $state(false);
	let ingestOnQuery = $state(false);
	let scheduled = $state(false);
	let cronExpression = $state('');
	let cronError = $state('');

	let fieldErrors = $state<Record<string, string>>({});
	let configValidated = $state(false);
	let validating = $state(false);
	let saving = $state(false);
	let error = $state('');
	let awsStatus = $state<{ available: boolean; sources: string[]; error?: string } | null>(null);
	// What the link to this page filled in, for the person to check
	let filledIn = $state<string[]>([]);
	// Set when the plugin would query a database it presets, which a link's source may not have
	let databaseWanted = $state(false);
	// The last connection test, cleared whenever the settings change so it never describes other settings
	let connectionTest = $state<ConnectionTestResult | null>(null);
	let testError = $state('');
	let testing = $state(false);

	// A community plugin's private endpoints and local paths are allowed once, when the pipeline is created
	const gate = new AllowanceGate();
	// The registry tier of each approved community plugin, for its badge in the list
	let tiers = $state<Record<string, string>>({});

	let index = $derived(STEPS.indexOf(step));
	let selectedPlugin = $derived(plugins.find((p) => p.id === selectedPluginId) ?? null);
	let selectedReady = $derived(selectedPlugin !== null && isInstalled(selectedPlugin));
	let queryCapable = $derived(selectedPlugin?.supports_query === true);
	let queryCount = $derived(plugins.filter((p) => p.supports_query).length);
	let connectedHere = $derived(
		existing.filter((p) => p.plugin_id === selectedPluginId).map((p) => p.name)
	);
	let shownPlugins = $derived.by(() => {
		const q = pluginSearch.trim().toLowerCase();
		return plugins
			.filter((p) => !queryOnly || p.supports_query)
			.filter(
				(p) =>
					!q ||
					p.name.toLowerCase().includes(q) ||
					p.id.toLowerCase().includes(q) ||
					p.description?.toLowerCase().includes(q)
			)
			.sort((a, b) => a.name.localeCompare(b.name));
	});

	let stepLabels = $derived<Record<Step, string>>({
		plugin: m.pipelines_step_choose_plugin(),
		basics: m.pipelines_step_basic_info(),
		configure: m.pipelines_step_configure(),
		schedule: m.pipelines_step_schedule_filter()
	});

	async function fetchPlugins() {
		try {
			loadingPlugins = true;
			const res = await fetchApi('/plugins');
			if (!res.ok) throw new Error(m.pipelines_error_load_plugins());
			const data = await res.json();
			plugins = Array.isArray(data?.plugins) ? data.plugins : [];
			pluginsStillLoading = Boolean(data?.loading);
		} catch {
			error = m.pipelines_error_load_plugins();
		} finally {
			loadingPlugins = false;
			if (pluginPollTimer) clearTimeout(pluginPollTimer);
			pluginPollTimer = pluginsStillLoading ? setTimeout(fetchPlugins, 2000) : null;
		}
	}

	async function fetchTiers() {
		try {
			const res = await listCommunity();
			tiers = Object.fromEntries(res.plugins.map((p) => [p.id, p.tier]));
		} catch {
			// Without them the badge says Community, which every approved plugin is unless installed from its image
		}
	}

	async function fetchExisting() {
		try {
			const res = await fetchApi('/ingestion/schedules?limit=200');
			if (res.ok) existing = (await res.json()).schedules ?? [];
		} catch {
			// Only the side column's "Already connected" line uses this
		}
	}

	async function fetchAwsStatus() {
		try {
			const res = await fetchApi('/plugins/aws/credentials/status');
			if (!res.ok) return;
			awsStatus = await res.json();
			// Credentials the server already has are the simplest choice, so they start selected
			if (awsStatus?.available) {
				config = {
					...config,
					credentials: { ...((config.credentials as ConfigObject) ?? {}), use_default: true }
				};
			}
		} catch {
			// Without the status the fields simply show
		}
	}

	/** Chooses a plugin, installing it first when it isn't installed; resolves to whether it is ready to configure. */
	async function choosePlugin(pluginId: string): Promise<boolean> {
		if (pluginId === selectedPluginId && selectedReady) return true;
		selectedPluginId = pluginId;
		installError = '';
		installForbidden = false;
		let plugin = plugins.find((p) => p.id === pluginId);
		if (plugin && !isInstalled(plugin)) {
			if (plugin.state === 'unavailable') {
				installError = plugin.error ?? m.pipelines_install_plugin_failed_body();
				return false;
			}
			installingId = pluginId;
			try {
				const installed = await installPlugin(pluginId);
				plugins = plugins.map((p) => (p.id === pluginId ? installed : p));
				plugin = installed;
			} catch (e) {
				if (e instanceof PluginInstallForbiddenError) installForbidden = true;
				else
					installError = e instanceof Error ? e.message : m.pipelines_install_plugin_failed_body();
				return false;
			} finally {
				installingId = '';
			}
			// Another plugin was picked while this one installed
			if (selectedPluginId !== pluginId) return false;
		}
		filledIn = [];
		databaseWanted = false;
		// The plugin's own settings start from its defaults; tags, links and filters carry over
		config = {
			...(plugin?.config_spec ? initializeConfigDefaults(plugin.config_spec) : {}),
			tags: config.tags ?? [],
			external_links: config.external_links ?? [],
			filter: config.filter ?? { include: [], exclude: [] }
		};
		fieldErrors = {};
		configValidated = false;
		connectionTest = null;
		testError = '';
		awsStatus = null;
		error = '';

		// Querying is on by default for plugins that support it, for people allowed to turn it on
		const canQuery = plugin?.supports_query === true && auth.hasPermission('access', 'manage');
		queryEnabled = canQuery;
		ingestOnQuery = canQuery;

		if (AWS_PLUGINS.includes(pluginId)) fetchAwsStatus();
		return true;
	}

	/** Lays what a link says over the plugin's defaults, and tells whether it said where the source is. */
	function fillFrom(params: URLSearchParams): boolean {
		const link = readLink(params, selectedPlugin?.config_spec ?? []);
		if (link.refused.length > 0) {
			const kept = new URL(page.url.href);
			for (const key of link.refused) kept.searchParams.delete(key);
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own address
			replaceState(kept, page.state);
		}
		if (link.name)
			givenName = freeName(
				link.name,
				existing.map((p) => p.name)
			);
		if (link.cron) {
			cronExpression = link.cron;
			scheduled = true;
		}
		if (link.filled.length === 0) return false;
		config = { ...config, ...link.config };
		const preset = selectedPlugin?.config_spec?.find((f) => f.name === 'query_database')?.default;
		if (preset && !link.config.query_database) {
			config.query_database = '';
			databaseWanted = true;
		}
		detectSourceType(selectedPlugin?.config_spec, config);
		filledIn = link.cron ? [...link.filled, m.pipelines_schedule_label()] : link.filled;
		return true;
	}

	function onConfigEdit(path: string) {
		if (fieldErrors[path]) {
			const next = { ...fieldErrors };
			delete next[path];
			fieldErrors = next;
		}
		configValidated = false;
		connectionTest = null;
		testError = '';
		gate.reset();
		detectSourceType(selectedPlugin?.config_spec, config);
	}

	async function runConnectionTest(trusting = false) {
		if (!selectedPlugin) return;
		testing = true;
		// Trusting keeps the certificate on the page until its test answers, so the button pressed does not vanish
		if (!trusting) connectionTest = null;
		testError = '';
		error = '';
		try {
			const tested = cleanConfigForSubmit(config, selectedPlugin.config_spec ?? []);
			const res = await testConnection(selectedPluginId, tested);
			if (!res.valid && res.errors?.length) {
				const errors: Record<string, string> = {};
				for (const e of res.errors) errors[e.field] = e.message;
				fieldErrors = errors;
				focusField(res.errors[0].field);
				await tick();
				const unshown = unshownErrors(res.errors, selectedPlugin?.config_spec);
				connectionTest = null;
				testError = unshown.length
					? m.pipelines_test_invalid_unshown({ details: unshown.join(' ') })
					: m.pipelines_test_invalid();
				return;
			}
			connectionTest = trustedHere.show(res.result, tested, selectedPluginId);
		} catch (e) {
			testError = e instanceof Error ? e.message : m.pipelines_test_error();
		} finally {
			testing = false;
		}
	}

	const trustedHere = new TrustedHere();

	// One press trusts a certificate nobody vouched for before. The test that follows must meet the same one, and nothing is kept until the pipeline is saved
	async function trustCertificate(fingerprint: string) {
		if (testing) return;
		const shown = connectionTest;
		trustedHere.trust(fingerprint, selectedPluginId);
		config[CERTIFICATE_FIELD] = fingerprint;
		onConfigEdit(CERTIFICATE_FIELD);
		connectionTest = shown;
		await runConnectionTest(true);
		// Creating the pipeline was waiting for this
		if (step === 'schedule' && (connectionTest?.succeeded || connectionTest?.timed_out)) create();
	}

	// How long creating a pipeline waits for a look at the certificate, which a server shows as soon as it answers
	const CERTIFICATE_WAIT = 10_000;

	// Shows a certificate nobody vouches for before the pipeline is saved, since a saved password would have to be entered again to trust it later. It is shown once: creating again goes ahead without it, and so does a server that does not answer
	async function stopsAtCertificate(cleaned: ConfigObject): Promise<boolean> {
		if (connectionTest || testError || cleaned[CERTIFICATE_FIELD]) return false;
		if (!certificateField(selectedPlugin?.config_spec, config)) return false;
		try {
			const res = await testConnection(
				selectedPluginId,
				cleaned,
				undefined,
				AbortSignal.timeout(CERTIFICATE_WAIT)
			);
			if (!res.result?.certificate) return false;
			connectionTest = trustedHere.show(res.result, cleaned, selectedPluginId);
			return true;
		} catch {
			return false;
		}
	}

	function goToSetting(path: string) {
		step = 'configure';
		focusField(path);
	}

	async function focusField(path: string) {
		await tick();
		const el = document.querySelector<HTMLElement>(`[data-field-path="${CSS.escape(path)}"]`);
		el?.scrollIntoView({ behavior: 'smooth', block: 'center' });
		el?.focus();
	}

	/** Puts the cursor in the first setting a link left for the person: a secret, or one that is needed. */
	async function focusFirstEmpty() {
		await tick();
		for (const f of selectedPlugin?.config_spec ?? []) {
			const isSecret = f.sensitive || f.type === 'password';
			const isNeeded = f.required || (databaseWanted && f.name === 'query_database');
			if (!(isSecret || isNeeded) || config[f.name]) continue;
			const el = document.querySelector<HTMLElement>(`[data-field-path="${CSS.escape(f.name)}"]`);
			// Settings in a closed section are there but can't be typed in
			if (!el?.checkVisibility()) continue;
			// Not where the page would have to scroll, as that hides what the link filled in
			if (el.getBoundingClientRect().bottom <= window.innerHeight) el.focus();
			return;
		}
	}

	async function validateConfig(): Promise<boolean> {
		if (!selectedPlugin) return false;
		if (databaseWanted && queryCapable && queryEnabled && !config.query_database) {
			fieldErrors = { query_database: m.pipelines_link_database_needed() };
			focusField('query_database');
			return false;
		}
		validating = true;
		fieldErrors = {};
		error = '';
		try {
			const res = await fetchApi('/ingestion/validate', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					plugin_id: selectedPluginId,
					config: cleanConfigForSubmit(config, selectedPlugin.config_spec ?? [])
				})
			});
			if (!res.ok) throw new Error(m.pipelines_error_validate());
			const result = await res.json();
			if (!result.valid && result.errors?.length > 0) {
				const errors: Record<string, string> = {};
				for (const e of result.errors) errors[e.field] = e.message;
				fieldErrors = errors;
				configValidated = false;
				focusField(result.errors[0].field);
				// An error with no field to highlight, such as on a setting a sign-in method fills in, or about no one setting, such as the plugin failing to start, is told in the banner
				await tick();
				const unshown = unshownErrors(result.errors, selectedPlugin?.config_spec);
				const details = unshown.join(' ');
				error = !unshown.length
					? m.pipelines_error_check_fields()
					: unshown.length === result.errors.length
						? m.pipelines_error_unshown_fields({ details })
						: m.pipelines_error_check_fields_and_unshown({ details });
				return false;
			}
			configValidated = true;
			return true;
		} catch (e) {
			error = e instanceof Error ? e.message : m.pipelines_error_validate();
			configValidated = false;
			return false;
		} finally {
			validating = false;
		}
	}

	async function next() {
		error = '';
		if (step === 'plugin') {
			if (!selectedPluginId) {
				error = m.pipelines_error_select_plugin();
				return;
			}
			if (!selectedReady && !(await choosePlugin(selectedPluginId))) return;
			step = 'basics';
		} else if (step === 'basics') {
			if (!name.trim()) {
				nameError = m.pipelines_error_name_required();
				focusField('name');
				return;
			}
			nameError = '';
			step = 'configure';
		} else if (step === 'configure') {
			if (await validateConfig()) step = 'schedule';
		} else {
			await create();
		}
		window.scrollTo({ top: 0 });
	}

	function back() {
		error = '';
		if (index > 0) step = STEPS[index - 1];
	}

	async function create() {
		if (saving) return;
		if (scheduled) {
			try {
				new Cron(cronExpression);
				cronError = '';
			} catch {
				cronError = m.pipelines_cron_invalid();
				return;
			}
		}
		saving = true;
		try {
			const cleaned = selectedPlugin?.config_spec
				? cleanConfigForSubmit(config, selectedPlugin.config_spec)
				: config;
			if (await stopsAtCertificate(cleaned)) return;
			if (!(await gate.check(name.trim(), selectedPluginId, cleaned))) return;
			const res = await fetchApi('/ingestion/schedules', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					name: name.trim(),
					description: description.trim(),
					owner_type: owner?.type ?? '',
					owner_id: owner?.id ?? '',
					plugin_id: selectedPluginId,
					config: cleaned,
					cron_expression: scheduled ? cronExpression.trim() : '',
					enabled: true,
					queryable: queryCapable && queryEnabled,
					ingest_on_query: queryCapable && queryEnabled && ingestOnQuery
				})
			});
			if (!res.ok) {
				const data = await res.json().catch(() => ({}));
				throw new Error(data.error || m.pipelines_error_create());
			}
			const created: { id?: string } = await res.json().catch(() => ({}));

			// A source is only useful once it is cataloged, so its first run starts straight away
			if (created.id) {
				const trigger = await fetchApi(
					`/ingestion/schedules/${encodeURIComponent(created.id)}/trigger`,
					{ method: 'POST' }
				).catch(() => null);
				if (trigger?.ok)
					toasts.success(
						(queryCapable && queryEnabled
							? m.pipelines_first_run_started
							: m.pipelines_first_run_running)({ name: name.trim() })
					);
			}

			goto(created.id ? resolve('/runs/[id]', { id: created.id }) : resolve('/runs'));
		} catch (e) {
			error = e instanceof Error ? e.message : m.pipelines_error_create();
		} finally {
			saving = false;
		}
	}

	onMount(() => {
		if (!get(encryptionConfigured)) {
			toasts.error(m.pipelines_error_encryption_not_configured());
			goto(resolve('/runs'));
			return;
		}
		// Links such as the gallery and the Query page's empty state can preselect a plugin or the querying filter
		const params = page.url.searchParams;
		if (params.get('query') === '1') queryOnly = true;
		fetchTiers();
		// The pipelines there are say which name is free
		Promise.all([fetchPlugins(), fetchExisting()]).then(() => {
			const preset = params.get('plugin');
			if (preset && plugins.some((p) => p.id === preset)) {
				choosePlugin(preset).then((ready) => {
					if (!ready) return;
					const filled = fillFrom(new URLSearchParams(params.toString()));
					step = filled ? 'configure' : 'basics';
					if (filled) focusFirstEmpty();
				});
			}
		});
	});

	onDestroy(() => {
		if (pluginPollTimer) clearTimeout(pluginPollTimer);
	});
</script>

<svelte:head>
	<title>{m.pipelines_new_pipeline()}</title>
</svelte:head>

{#snippet tested()}
	<ConnectionTestCallout
		result={connectionTest}
		error={testError}
		spec={selectedPlugin?.config_spec}
		ongoto={goToSetting}
		certificateField={certificateField(selectedPlugin?.config_spec, config)}
		{testing}
		ontrust={trustCertificate}
	/>
{/snippet}

<div class="mm-stack" style="max-inline-size: 72rem">
	<mm-page-header heading={m.pipelines_new_pipeline()}></mm-page-header>

	<mm-stepper
		label={m.pipelines_new_pipeline()}
		value={step}
		navigable
		onmm-step-change={(e: CustomEvent<{ value: string }>) => {
			error = '';
			// The later steps need the plugin's settings, which only an installed plugin has
			if (e.detail.value !== 'plugin' && !selectedReady) {
				error = m.pipelines_error_select_plugin();
				return;
			}
			step = e.detail.value as Step;
		}}
	>
		<mm-step
			value="plugin"
			label={stepLabels.plugin}
			description={index > 0 ? (selectedPlugin?.name ?? '') : ''}
		></mm-step>
		<mm-step value="basics" label={stepLabels.basics} description={index > 1 ? name : ''}></mm-step>
		<mm-step
			value="configure"
			label={stepLabels.configure}
			description={index > 2 && configValidated
				? connectionTest?.succeeded
					? m.pipelines_step_connection_tested()
					: m.pipelines_step_settings_checked()
				: ''}
			error={step === 'configure' &&
				(Object.keys(fieldErrors).length > 0 ||
					(connectionTest !== null &&
						!connectionTest.succeeded &&
						!connectionTest.timed_out &&
						(!connectionTest.certificate || connectionTest.certificate.changed)))}
		></mm-step>
		<mm-step value="schedule" label={stepLabels.schedule}></mm-step>
	</mm-stepper>

	<form
		class="mm-split"
		style="gap: var(--space-12)"
		aria-label={m.pipelines_form_label({ step: stepLabels[step] })}
		novalidate
		onsubmit={(e) => {
			e.preventDefault();
			next();
		}}
	>
		<div class="mm-stack" bind:this={stepContent}>
			{#if error}
				<mm-callout tone="danger" compact heading={error}></mm-callout>
			{/if}

			{#if step === 'plugin'}
				<mm-section description={m.pipelines_choose_plugin_hint()}>
					<div class="mm-stack" style="--mm-gap: var(--space-4)">
						{#if pluginsStillLoading}
							<mm-callout tone="info" compact heading={m.pipelines_plugins_still_loading_list()}
							></mm-callout>
						{/if}
						<div class="mm-cluster" style="--mm-gap: var(--space-3)">
							<mm-search-field
								label={m.pipelines_search_plugins_placeholder()}
								hide-label
								placeholder={m.pipelines_search_plugins_placeholder()}
								value={pluginSearch}
								style="flex: 1; min-inline-size: 12rem"
								oninput={(e: Event) => (pluginSearch = (e.currentTarget as HTMLInputElement).value)}
								onmm-search={(e: CustomEvent<{ value: string }>) => {
									e.preventDefault();
									if (shownPlugins.length === 1) choosePlugin(shownPlugins[0].id);
								}}
							></mm-search-field>
							{#if queryCount > 0}
								<mm-filter-pill
									pressed={queryOnly}
									count={queryCount}
									onmm-change={(e: CustomEvent<{ pressed: boolean }>) =>
										(queryOnly = e.detail.pressed)}
								>
									<mm-icon slot="start" name="terminal"></mm-icon>{m.plugins_filter_queryable()}
								</mm-filter-pill>
							{/if}
						</div>
						{#if loadingPlugins && plugins.length === 0}
							<mm-skeleton count={6}></mm-skeleton>
						{:else if shownPlugins.length === 0}
							<mm-empty-state
								compact
								heading={m.plugins_gallery_no_match_heading()}
								description={m.plugins_gallery_no_match_body()}
							></mm-empty-state>
						{:else}
							<mm-list aria-label={m.pipelines_available_plugins_aria()}>
								{#each shownPlugins as p (p.id)}
									<mm-list-item
										interactive
										selected={p.id === selectedPluginId}
										secondary={isCommunityId(p.id) ? undefined : p.description}
										onmm-activate={() => choosePlugin(p.id)}
									>
										{#if isCommunityId(p.id)}
											<span slot="secondary" class="mm-stack" style="--mm-gap: 0">
												<span>{p.description}</span>
												<span>
													{m.community_third_party_published_by({
														owner: communityOwner(p.id)
													})}
												</span>
											</span>
										{/if}
										<mm-provider-logo
											slot="start"
											provider={pluginLogo(p.id, p.icon)}
											size="20"
											decorative
										></mm-provider-logo>
										{p.name}
										{#if isCommunityId(p.id)}
											<span slot="badges"><TierBadge tier={tiers[p.id] ?? 'community'} /></span>
										{:else if !isInstalled(p)}
											<span slot="badges"><mm-tag>{m.plugins_state_not_installed()}</mm-tag></span>
										{/if}
										{#if p.supports_query}
											<span slot="end" class="mm-cluster" style="--mm-gap: var(--space-1)">
												<mm-icon name="terminal" aria-hidden="true"></mm-icon>
												<mm-text variant="caption">{m.plugins_filter_queryable()}</mm-text>
											</span>
										{/if}
									</mm-list-item>
								{/each}
							</mm-list>
						{/if}
						{#if installingId}
							<mm-callout
								tone="info"
								compact
								heading={m.pipelines_installing_plugin({
									name: selectedPlugin?.name ?? installingId
								})}
								description={m.pipelines_installing_plugin_body()}
							></mm-callout>
						{:else if installForbidden}
							<mm-empty-state
								compact
								heading={m.common_no_access_heading({
									thing: m.pipelines_install_no_access_thing()
								})}
								description={m.common_no_access_body()}
							></mm-empty-state>
						{:else if installError}
							<mm-callout
								tone="danger"
								compact
								heading={m.pipelines_install_plugin_failed({
									name: selectedPlugin?.name ?? selectedPluginId
								})}
							>
								{installError}
								{#if selectedPlugin?.state !== 'unavailable'}
									<mm-button
										slot="actions"
										size="sm"
										icon="refresh"
										onclick={() => choosePlugin(selectedPluginId)}
									>
										{m.common_retry()}
									</mm-button>
								{/if}
							</mm-callout>
						{/if}
					</div>
				</mm-section>
			{:else if step === 'basics'}
				<mm-section>
					<div class="mm-stack" style="--mm-gap: var(--space-5)">
						<mm-text-field
							label={m.pipelines_name_label()}
							name="name"
							mono
							required
							maxlength={63}
							autocomplete="off"
							placeholder={m.pipelines_name_placeholder()}
							help={m.pipelines_name_help()}
							error={nameError}
							value={name}
							data-field-path="name"
							onmm-input={(e: CustomEvent<{ value: string }>) => {
								givenName = e.detail.value;
								gate.reset();
								if (nameError && name.trim()) nameError = '';
							}}
						></mm-text-field>
						<PipelineDetailsFields bind:description bind:owner />
					</div>
				</mm-section>
			{:else if step === 'configure'}
				<div class="mm-stack" style="--mm-gap: var(--space-6)">
					{#if queryCapable}
						<QueryAccessSection bind:queryEnabled bind:ingestOnQuery />
					{/if}
					{#if filledIn.length > 0}
						<mm-callout
							tone="info"
							compact
							heading={m.pipelines_link_filled({ settings: formatList(filledIn) })}
						></mm-callout>
					{/if}
					{@render tested()}
					{#if selectedPlugin?.config_spec && selectedPlugin.config_spec.length > 0}
						<ConfigFields
							pluginId={selectedPluginId}
							spec={selectedPlugin.config_spec}
							bind:config
							{fieldErrors}
							{awsStatus}
							fromLink={filledIn.length > 0}
							onedit={onConfigEdit}
						/>
					{:else}
						<mm-text block variant="dense" tone="secondary">{m.pipelines_no_config_hint()}</mm-text>
					{/if}
				</div>
			{:else}
				{#if testError || (connectionTest && !connectionTest.succeeded && !connectionTest.timed_out)}
					{@render tested()}
				{/if}
				<ScheduleFields bind:cronExpression bind:scheduled bind:config {cronError} />
			{/if}

			{#if step === 'schedule' && gate.needs}
				<AllowanceConfirm needs={gate.needs} />
			{/if}

			<hr class="mm-rule" />
			<div class="mm-cluster">
				<mm-button variant="ghost" href={resolve('/runs')}>{m.common_cancel()}</mm-button>
				<span class="mm-push"></span>
				{#if index > 0}
					<mm-button variant="secondary" icon="arrow-back" onclick={back}>
						{m.common_back()}
					</mm-button>
				{/if}
				<mm-button
					variant="primary"
					type="submit"
					loading={validating || saving || installingId !== ''}
					disabled={validating ||
						saving ||
						testing ||
						installingId !== '' ||
						(step === 'plugin' && !selectedPluginId)}
				>
					{step === 'schedule'
						? gate.needs
							? m.community_allow_and_create()
							: m.pipelines_create_pipeline()
						: step === 'configure'
							? m.pipelines_check_and_continue()
							: m.pipelines_continue()}
				</mm-button>
			</div>
		</div>

		<aside class="mm-stack" style="--mm-gap: var(--space-4)" aria-label={m.pipelines_help_label()}>
			{#if step === 'schedule'}
				<mm-heading level={2} variant="heading-sm">{m.pipelines_when_created()}</mm-heading>
				<mm-description-list layout="stacked">
					<mm-description term={m.pipelines_first_run()}>
						{m.pipelines_first_run_now()}
					</mm-description>
					{#if connectionTest?.succeeded}
						<mm-description term={m.pipelines_tables_visible()}>
							{formatNumber(connectionTest.tables)}
						</mm-description>
					{/if}
					{#if queryCapable}
						<mm-description term={m.plugins_query_card_title()}>
							{queryEnabled ? m.pipelines_answers_queries_yes() : m.common_no()}
						</mm-description>
					{/if}
				</mm-description-list>
			{:else if selectedPlugin}
				<PluginSummary plugin={selectedPlugin} />
				{#if step === 'plugin'}
					<mm-description-list layout="stacked">
						{#if selectedPlugin.catalogs?.length}
							<mm-description term={m.pipelines_catalogs_label()}>
								{formatList(selectedPlugin.catalogs)}
							</mm-description>
						{/if}
						<mm-description term={m.pipelines_lineage_label()}>
							{selectedPlugin.produces_lineage
								? m.pipelines_lineage_yes()
								: m.pipelines_lineage_no()}
						</mm-description>
						{#if connectedHere.length > 0}
							<mm-description term={m.pipelines_already_connected()}>
								{connectedHere.join(', ')}
							</mm-description>
						{/if}
					</mm-description-list>
				{:else if step === 'configure'}
					<div>
						<mm-button
							variant="secondary"
							icon="cable"
							loading={testing}
							disabled={testing || validating}
							onclick={() => runConnectionTest()}
						>
							{m.pipelines_test_connection()}
						</mm-button>
					</div>
				{/if}
			{/if}
		</aside>
	</form>
</div>
