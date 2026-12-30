<script lang="ts">
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { get } from 'svelte/store';
	import { Cron } from 'croner';
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { encryptionConfigured } from '#lib/stores/encryption.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { getPipelineTools } from '#lib/changes/api.ts';
	import { formatList } from '#lib/utils/format.ts';
	import QueryAccessSection from '#components/dataquery/QueryAccessSection.svelte';
	import ConfigFields from '#components/runs/ConfigFields.svelte';
	import ConnectionTestCallout from '#components/runs/ConnectionTestCallout.svelte';
	import PipelineDetailsFields from '#components/runs/PipelineDetailsFields.svelte';
	import PluginSummary from '#components/runs/PluginSummary.svelte';
	import type { Owner } from '#lib/dataproducts/types.ts';
	import ScheduleFields from '#components/runs/ScheduleFields.svelte';
	import AllowanceConfirm from '#components/runs/AllowanceConfirm.svelte';
	import { AllowanceGate } from '#components/runs/allowanceGate.svelte.ts';
	import { bringIntoView } from '#components/runs/bringIntoView.ts';
	import { ConnectionAnswer } from '#components/runs/connectionAnswer.svelte.ts';
	import { installPlugin } from '#lib/plugins/api.ts';
	import {
		AWS_PLUGINS,
		CERTIFICATE_FIELD,
		certificateField,
		TrustedHere,
		changedSwitch,
		findsJoins,
		askedAgain,
		configToSave,
		unshownErrors,
		detectSourceType,
		fieldLabel,
		fillMissingDefaults,
		isInstalled,
		openConfig,
		testConnection,
		type ConfigObject,
		type EditedConfig,
		type Pipeline,
		type PluginInfo
	} from '#components/runs/pipeline.ts';
	import { serverIdentities, type PipelineIdentity } from '#lib/integrations/signIn.ts';

	interface EditConfig extends ConfigObject {
		tags?: string[];
		external_links?: { name: string; url: string }[];
		filter?: { include?: string[]; exclude?: string[] };
	}

	const pipelineId = page.params.id ?? '';

	// Editing uses the create flow's sections on one page, in the same order, since everything already has a value
	let plugins = $state<PluginInfo[]>([]);
	let pluginsStillLoading = $state(false);
	let pluginPollTimer: ReturnType<typeof setTimeout> | null = null;
	let loading = $state(true);
	let loadError = $state('');
	let pluginId = $state('');
	let originalName = $state('');
	let name = $state('');
	let nameError = $state('');
	let description = $state('');
	let owner = $state<Owner | null>(null);
	let config = $state<EditConfig>({});
	const answer = new ConnectionAnswer(
		// A source that trusts Marmot knows the pipeline by its name
		() => (config.audience ? `${pluginId} ${name.trim()}` : pluginId),
		() => config
	);
	let testing = $derived(answer.running);
	let found = $state<HTMLElement>();
	// The settings as they were saved and first shown, and the fields edited since: what nobody touched is not sent as a choice
	let opened = $state.raw<EditedConfig>({ saved: {}, shown: {} });
	let touched = $state<string[]>([]);
	let queryEnabled = $state(false);
	let ingestOnQuery = $state(false);
	let checkTables = $state<boolean>();
	let loadedCheckTables = $state<boolean>();
	let served = $state(false);
	let scheduled = $state(false);
	let cronExpression = $state('');
	let cronError = $state('');
	let disableSchedule = $state(false);
	let fieldErrors = $state<Record<string, string>>({});
	let saving = $state(false);
	// An asset whose links wait for the name of a cluster links here for it. The field is far from the end of the form, and the name counts only once the pipeline has run
	const forName = page.url.searchParams.get('name') === '1';
	let error = $state('');
	let banner = $state<HTMLElement | null>(null);
	// How the source signs in, of the ways its plugin offers, and the setting a way chosen anew still needs
	let signInId = $state('');
	let signInMissing = $state('');
	let identities = $state<string[]>([]);
	// What the source trusts now, and whether the steps to have it trust Marmot are unfolded
	let trusted = $state.raw<PipelineIdentity>();
	let stepsOpen = $state(false);
	// A new name is a new subject, which the source does not trust yet
	let renamed = $derived(
		trusted?.audience === undefined ||
			trusted.subject.startsWith('pipeline-id:') ||
			['', originalName].includes(name.trim())
			? ''
			: name.trim()
	);
	let awsStatus = $state<{ available: boolean; sources: string[]; error?: string } | null>(null);

	let plugin = $derived(plugins.find((p) => p.id === pluginId) ?? null);
	let queryCapable = $derived(plugin?.supports_query === true);
	// The lists a tool that is on and changes things goes by, those that may change beside a kept secret, and the secrets saving takes again
	let toolLists = $state.raw<{ widens: string[]; free: string[] }>({ widens: [], free: [] });
	let enterAgain = $derived(askedAgain(toSend(), opened, toolLists, plugin?.config_spec ?? []));

	$effect(() => {
		setCrumbs([
			{ label: m.runs_heading(), href: resolve('/runs') },
			{ label: originalName || pipelineId, href: resolve('/runs/[id]', { id: pipelineId }) },
			{ label: m.common_edit() }
		]);
	});

	async function fetchPlugins() {
		try {
			const res = await fetchApi('/plugins');
			if (!res.ok) throw new Error(m.pipelines_error_load_plugins());
			const data = await res.json();
			plugins = Array.isArray(data?.plugins) ? data.plugins : [];
			pluginsStillLoading = Boolean(data?.loading);
		} catch {
			error = m.pipelines_error_load_plugins();
		} finally {
			if (pluginPollTimer) clearTimeout(pluginPollTimer);
			pluginPollTimer = pluginsStillLoading ? setTimeout(fetchPlugins, 2000) : null;
		}
	}

	// A pipeline's plugin is always installed, but this replica may not have loaded it yet; installing again loads it here, and the settings come with it
	let loadingPluginHere = false;
	let askedForPlugin = $state(false);
	$effect(() => {
		const entry = plugins.find((p) => p.id === pluginId);
		if (!entry || loadingPluginHere) return;
		if (isInstalled(entry) && entry.config_spec?.length) return;
		if (entry.origin === 'community' || entry.origin === 'local') return;
		loadingPluginHere = true;
		installPlugin(pluginId)
			.then((installed) => (plugins = plugins.map((p) => (p.id === installed.id ? installed : p))))
			.catch((e) => (error = e instanceof Error ? e.message : m.pipelines_error_load_plugins()))
			.finally(() => (askedForPlugin = true));
	});

	// The form may open before this replica has loaded the plugin, so without knowing its defaults
	let knowsDefaults = $state(true);
	$effect(() => {
		const spec = plugin?.config_spec;
		if (knowsDefaults || !spec?.length) return;
		untrack(() => {
			const shown = structuredClone(opened.shown);
			for (const c of [config, shown]) {
				fillMissingDefaults(spec, c);
				detectSourceType(spec, c);
			}
			opened = { ...opened, shown };
			knowsDefaults = true;
		});
	});

	async function fetchPipeline() {
		try {
			const res = await fetchApi(`/ingestion/schedules/${encodeURIComponent(pipelineId)}`);
			if (!res.ok) throw new Error(m.pipelines_error_load_pipeline());
			const pipeline: Pipeline = await res.json();
			originalName = pipeline.name;
			trusted = pipeline.identity;
			name = pipeline.name;
			description = pipeline.description ?? '';
			owner =
				pipeline.owner_type && pipeline.owner_id
					? { id: pipeline.owner_id, type: pipeline.owner_type, name: pipeline.owner_name ?? '' }
					: null;
			pluginId = pipeline.plugin_id;
			cronExpression = pipeline.cron_expression || '';
			scheduled = !!pipeline.cron_expression;
			disableSchedule = !pipeline.enabled && !!pipeline.cron_expression;
			queryEnabled = pipeline.queryable === true;
			ingestOnQuery = pipeline.ingest_on_query === true;
			checkTables = pipeline.check_tables;
			loadedCheckTables = pipeline.check_tables;
			served = !!pipeline.served_by_id;

			const spec = plugins.find((p) => p.id === pipeline.plugin_id)?.config_spec;
			const { config: filled, ...before } = openConfig(pipeline.config, spec);
			opened = before;
			config = filled;
			knowsDefaults = !!spec?.length;

			// The Query page's "Turn on" link arrives with ?query=1, so the switch is flipped and shown, ready to save
			if (page.url.searchParams.get('query') === '1' && auth.hasPermission('access', 'manage')) {
				queryEnabled = true;
				ingestOnQuery = true;
				await tick();
				document.getElementById('query-access')?.scrollIntoView({ behavior: 'smooth' });
			}
		} catch (e) {
			loadError = e instanceof Error ? e.message : m.pipelines_error_load_pipeline();
		}
	}

	async function fetchAwsStatus() {
		try {
			const res = await fetchApi('/plugins/aws/credentials/status');
			if (res.ok) awsStatus = await res.json();
		} catch {
			// Without the status the fields simply show
		}
	}

	// A community plugin's private endpoints and local paths the settings now name are allowed once, when they are saved
	const gate = new AllowanceGate();

	function toSend(): ConfigObject {
		return configToSave($state.snapshot(config), opened, touched, plugin?.config_spec ?? []);
	}

	function onConfigEdit(path: string) {
		if (!touched.includes(path)) touched.push(path);
		gate.reset();
		if (fieldErrors[path]) {
			const next = { ...fieldErrors };
			delete next[path];
			fieldErrors = next;
		}
		detectSourceType(plugin?.config_spec, config);
	}

	/** Points at what the way to sign in still needs; false when it has everything. */
	function stopsAtSignIn(): boolean {
		if (!signInMissing) return false;
		const field = fieldLabel(plugin?.config_spec, signInMissing) ?? signInMissing;
		fieldErrors = { [signInMissing]: m.signin_needed({ field }) };
		focusField(signInMissing);
		return true;
	}

	// The pipeline's id goes with the test so secrets shown masked are tried with their stored values
	async function runConnectionTest(trusting = false) {
		if (!plugin || stopsAtSignIn()) return;
		const asked = answer.ask();
		// Trusting keeps the certificate on the page until its test answers, so the button pressed does not vanish
		if (!trusting) answer.clear();
		error = '';
		try {
			const tested = toSend();
			const res = await testConnection(pluginId, tested, {
				scheduleId: pipelineId,
				name: name.trim(),
				signal: asked.signal
			});
			if (!answer.belongs(asked)) return;
			if (!res.valid && res.errors?.length) {
				const errors: Record<string, string> = {};
				for (const e of res.errors) errors[e.field] = e.message;
				fieldErrors = errors;
				focusField(res.errors[0].field);
				await tick();
				const unshown = unshownErrors(res.errors, plugin?.config_spec);
				answer.give(
					asked,
					null,
					unshown.length
						? m.pipelines_test_invalid_unshown({ details: unshown.join(' ') })
						: m.pipelines_test_invalid()
				);
				return;
			}
			answer.give(asked, trustedHere.show(res.result, tested, pluginId));
			if (res.result?.identity_refused) stepsOpen = true;
		} catch (e) {
			if (!answer.belongs(asked)) return;
			answer.give(asked, null, e instanceof Error ? e.message : m.pipelines_test_error());
		} finally {
			answer.end(asked);
			if (answer.belongs(asked)) bringIntoView(() => found);
		}
	}

	const trustedHere = new TrustedHere();

	// One press trusts a certificate nobody vouched for before. The test that follows must meet the same one, and nothing is kept until the pipeline is saved
	function trustCertificate(fingerprint: string) {
		if (testing) return;
		const { shown } = answer;
		trustedHere.trust(fingerprint, pluginId);
		config[CERTIFICATE_FIELD] = fingerprint;
		onConfigEdit(CERTIFICATE_FIELD);
		answer.keep(shown);
		runConnectionTest(true);
	}

	function showSteps() {
		stepsOpen = true;
		focusField('sign_in_steps');
	}

	async function focusField(path: string) {
		await tick();
		const el = document.querySelector<HTMLElement>(`[data-field-path="${CSS.escape(path)}"]`);
		el?.scrollIntoView({ behavior: 'smooth', block: 'center' });
		el?.focus();
	}

	async function validateConfig(): Promise<boolean> {
		if (!plugin) return true;
		if (stopsAtSignIn()) return false;
		const res = await fetchApi('/ingestion/validate', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({
				plugin_id: pluginId,
				config: toSend()
			})
		});
		if (!res.ok) throw new Error(m.pipelines_error_validate());
		const result = await res.json();
		if (!result.valid && result.errors?.length > 0) {
			const errors: Record<string, string> = {};
			for (const e of result.errors) errors[e.field] = e.message;
			fieldErrors = errors;
			focusField(result.errors[0].field);
			// An error with no field to highlight, such as on a setting a sign-in method fills in, is told in the banner
			await tick();
			const unshown = unshownErrors(result.errors, plugin?.config_spec);
			const details = unshown.join(' ');
			error = !unshown.length
				? m.pipelines_error_check_fields()
				: unshown.length === result.errors.length
					? m.pipelines_error_unshown_fields({ details })
					: m.pipelines_error_check_fields_and_unshown({ details });
			return false;
		}
		return true;
	}

	async function save(run = false) {
		error = '';
		fieldErrors = {};
		if (!name.trim()) {
			nameError = m.pipelines_error_name_required();
			focusField('name');
			return;
		}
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
			if (!(await validateConfig())) return;
			const cleaned = toSend();
			if (!(await gate.check(name.trim(), pluginId, cleaned))) return;
			const res = await fetchApi(`/ingestion/schedules/${encodeURIComponent(pipelineId)}`, {
				method: 'PUT',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					name: name.trim(),
					description: description.trim(),
					owner_type: owner?.type ?? '',
					owner_id: owner?.id ?? '',
					plugin_id: pluginId,
					config: cleaned,
					cron_expression: scheduled ? cronExpression.trim() : '',
					// A pipeline without a schedule only runs when started, so it is always enabled
					enabled: scheduled ? !disableSchedule : true,
					queryable: queryCapable && queryEnabled,
					ingest_on_query: queryCapable && queryEnabled && ingestOnQuery,
					check_tables: changedSwitch(loadedCheckTables, checkTables)
				})
			});
			if (!res.ok) {
				const data = await res.json().catch(() => ({}));
				throw new Error(data.error || m.pipelines_error_update());
			}
			toasts.success(m.pipelines_saved({ name: name.trim() }));
			if (run) {
				const started = await fetchApi(
					`/ingestion/schedules/${encodeURIComponent(pipelineId)}/trigger`,
					{ method: 'POST' }
				).catch(() => null);
				if (!started?.ok) toasts.error(m.runs_trigger_error());
			}
			// Connected again, tools read no private repository until somebody chooses them
			const reconnected =
				typeof config.connection === 'string' &&
				!['', '********'].includes(config.connection) &&
				auth.hasPermission('tool', 'manage');
			goto(resolve(reconnected ? '/runs/[id]?tab=tools' : '/runs/[id]', { id: pipelineId }));
		} catch (e) {
			error = e instanceof Error ? e.message : m.pipelines_error_update();
			// The form is long and the banner is at its top, out of sight of the button that was pressed
			await tick();
			banner?.scrollIntoView({ behavior: 'smooth', block: 'center' });
		} finally {
			saving = false;
		}
	}

	onMount(async () => {
		if (!get(encryptionConfigured)) {
			toasts.error(m.pipelines_error_encryption_not_configured());
			goto(resolve('/runs'));
			return;
		}
		[identities] = await Promise.all([serverIdentities(), fetchPlugins()]);
		await fetchPipeline();
		loading = false;
		if (forName) focusField('cluster_name');
		// A run that the source turned down links here for the steps
		if (page.url.searchParams.get('steps') === '1') showSteps();
		if (AWS_PLUGINS.includes(pluginId)) fetchAwsStatus();
		// Without them saving still says what to enter again
		getPipelineTools(pipelineId).then(
			(tools) => (toolLists = { widens: tools.secret_lists ?? [], free: tools.free_lists ?? [] }),
			() => {}
		);
	});

	// A run that stopped at a certificate links here to have it checked. That waits for the plugin's defaults, as they are settings the answer belongs to
	let testWanted = page.url.searchParams.get('test') === '1';
	// A plugin without settings has no defaults to wait for
	let noDefaultsToCome = $derived(
		!pluginsStillLoading &&
			!plugin?.config_spec?.length &&
			(!plugin || askedForPlugin || plugin.origin === 'community' || plugin.origin === 'local')
	);
	$effect(() => {
		if (loading || !testWanted || !(knowsDefaults || noDefaultsToCome)) return;
		testWanted = false;
		untrack(() => runConnectionTest());
	});

	onDestroy(() => {
		if (pluginPollTimer) clearTimeout(pluginPollTimer);
	});
</script>

<svelte:head>
	<title>{m.pipelines_edit_pipeline()}</title>
</svelte:head>

{#snippet tested()}
	<ConnectionTestCallout
		result={answer.result}
		error={answer.error}
		counts={answer.counts}
		bind:found
		spec={plugin?.config_spec}
		ongoto={focusField}
		certificateField={certificateField(plugin?.config_spec, config)}
		{testing}
		ontrust={trustCertificate}
		provider={plugin?.name}
		onsteps={showSteps}
	/>
{/snippet}

{#if loadError}
	<mm-callout tone="danger" heading={loadError}>
		<mm-button slot="actions" size="sm" variant="secondary" href={resolve('/runs')}>
			{m.plugins_back_to_plugins()}
		</mm-button>
	</mm-callout>
{:else}
	<div class="mm-stack" style="max-inline-size: 72rem">
		<mm-page-header heading={m.pipelines_edit_pipeline()}></mm-page-header>

		{#if loading}
			<mm-skeleton count={6}></mm-skeleton>
		{:else}
			<form
				class="mm-split"
				style="gap: var(--space-12)"
				aria-label={m.pipelines_edit_pipeline()}
				novalidate
				onsubmit={(e) => {
					e.preventDefault();
					save(forName);
				}}
			>
				<div class="mm-stack" style="--mm-gap: var(--space-8)">
					{#if error}
						<mm-callout bind:this={banner} tone="danger" urgent compact heading={error}
						></mm-callout>
					{/if}
					{#if pluginsStillLoading}
						<mm-callout tone="info" compact heading={m.pipelines_plugins_still_loading_view()}
						></mm-callout>
					{/if}

					{#if queryCapable}
						<QueryAccessSection
							bind:queryEnabled
							bind:ingestOnQuery
							bind:checkTables
							checkable={plugin?.checks_tables && !served}
							counting={loadedCheckTables !== false}
							bills={pluginId === 'bigquery'}
							joins={findsJoins(pluginId)}
						/>
					{/if}

					<mm-section heading={m.pipelines_step_basic_info()}>
						<div class="mm-stack" style="--mm-gap: var(--space-5)">
							<mm-text-field
								label={m.pipelines_name_label()}
								name="name"
								mono
								required
								maxlength={63}
								autocomplete="off"
								help={m.pipelines_name_help()}
								error={nameError}
								value={name}
								data-field-path="name"
								onmm-input={(e: CustomEvent<{ value: string }>) => {
									name = e.detail.value;
									gate.reset();
									if (nameError && name.trim()) nameError = '';
								}}
							></mm-text-field>
							{#if renamed}
								<mm-callout
									tone="warning"
									compact
									heading={m.signin_renamed({ provider: plugin?.name ?? pluginId, name: renamed })}
								></mm-callout>
							{/if}
							<PipelineDetailsFields bind:description bind:owner />
						</div>
					</mm-section>

					{#if plugin?.config_spec && plugin.config_spec.length > 0}
						<mm-section heading={m.pipelines_step_configure()}>
							<div class="mm-stack" style="--mm-gap: var(--space-6)">
								{@render tested()}
								<ConfigFields
									{pluginId}
									spec={plugin.config_spec}
									bind:config
									{fieldErrors}
									{awsStatus}
									onedit={onConfigEdit}
									unchosen={(path) => !(path in opened.saved) && !touched.includes(path)}
									signIn={plugin.sign_in}
									{identities}
									bind:signInId
									bind:signInMissing
									bind:stepsOpen
									pluginName={plugin.name}
									pipelineName={name}
									{pipelineId}
									saved={opened.saved}
								/>
							</div>
						</mm-section>
					{:else}
						{@render tested()}
					{/if}

					<mm-section heading={m.pipelines_step_schedule_filter()}>
						<ScheduleFields
							bind:cronExpression
							bind:scheduled
							bind:config
							bind:disableSchedule
							showPause
							{cronError}
						/>
					</mm-section>

					{#if gate.needs}
						<AllowanceConfirm needs={gate.needs} />
					{/if}

					{#if enterAgain.secrets.length > 0}
						<mm-callout
							tone="warning"
							compact
							heading={enterAgain.widened
								? m.pipelines_tools_enter_again({ secret: formatList(enterAgain.secrets) })
								: m.pipelines_settings_enter_again({ secret: formatList(enterAgain.secrets) })}
						></mm-callout>
					{/if}

					<hr class="mm-rule" />
					<div class="mm-cluster" class:within-reach={forName}>
						<mm-button variant="ghost" href={resolve('/runs/[id]', { id: pipelineId })}>
							{m.common_cancel()}
						</mm-button>
						<span class="mm-push"></span>
						{#if forName}
							<mm-text variant="caption" tone="secondary">
								{m.pipelines_name_counts_after_run()}
							</mm-text>
							<mm-button variant="secondary" disabled={saving} onclick={() => save()}>
								{m.pipelines_save_changes()}
							</mm-button>
						{/if}
						<mm-button variant="primary" type="submit" loading={saving} disabled={saving}>
							{gate.needs
								? m.community_allow_and_save()
								: forName
									? m.pipelines_save_and_run()
									: m.pipelines_save_changes()}
						</mm-button>
					</div>
				</div>

				<aside
					class="mm-stack"
					style="--mm-gap: var(--space-4)"
					aria-label={m.pipelines_help_label()}
				>
					{#if plugin}
						<PluginSummary {plugin} />
						<!-- design-check-allow button-caption: says why the plugin cannot be changed -->
						<mm-text block variant="caption" tone="secondary">
							{m.pipelines_plugin_locked_hint()}
						</mm-text>
						<div>
							<mm-button
								variant="secondary"
								icon="cable"
								loading={testing}
								disabled={testing || saving}
								onclick={() => runConnectionTest()}
							>
								{m.pipelines_test_connection()}
							</mm-button>
						</div>
					{/if}
				</aside>
			</form>
		{/if}
	</div>
{/if}

<style>
	/* From an asset's question the field is all there is to change, so saving it stays in reach */
	.within-reach {
		position: sticky;
		/* The app's own padding is under the page, where what scrolls by would show */
		inset-block-end: calc(var(--under, var(--space-8)) * -1);
		padding-block: var(--space-3);
		background: var(--mm-paper);
		border-block-start: 1px solid var(--mm-rule);
	}
</style>
