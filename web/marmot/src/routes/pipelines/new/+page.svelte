<script lang="ts">
	import { holdsPassword } from '#lib/connect/parse.ts';
	import FoundSources from '#components/runs/FoundSources.svelte';
	import { listSuggestions, type SourceSuggestion } from '#lib/connect/suggestions.ts';
	import { pluginLogo } from '#lib/plugins/logo.ts';
	import '@marmotdata/elements/stepper.js';
	import '@marmotdata/elements/filter-pill.js';
	import { onDestroy, onMount, tick } from 'svelte';
	import { afterNavigate, beforeNavigate, goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { get } from 'svelte/store';
	import { Cron } from 'croner';
	import { fetchApi } from '#lib/api.ts';
	import { onAccessChange } from '#lib/iam/myAccess.ts';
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
	import { bringIntoView } from '#components/runs/bringIntoView.ts';
	import { Presses } from '#components/runs/presses.ts';
	import { ConnectionAnswer } from '#components/runs/connectionAnswer.svelte.ts';
	import NoAccess from '#components/ui/NoAccess.svelte';
	import TierBadge from '#components/settings/plugins/TierBadge.svelte';
	import { communityOwner, isCommunityId, listCommunity } from '#lib/plugins/community.ts';
	import { installPlugin, PluginInstallForbiddenError } from '#lib/plugins/api.ts';
	import {
		AWS_PLUGINS,
		CERTIFICATE_FIELD,
		certificateField,
		TrustedHere,
		configToCreate,
		refusedLogin,
		withoutDetails,
		withoutSecrets,
		hasRequired,
		unshownErrors,
		detectSourceType,
		findsJoins,
		formatList,
		fieldLabel,
		holderOf,
		initializeConfigDefaults,
		isInstalled,
		testConnection,
		type ConfigField,
		type ConfigObject,
		type LessSafeSetting,
		type Pipeline,
		type PluginInfo
	} from '#components/runs/pipeline.ts';
	import { addressIn, freeName, readLink, settingsIn } from '#components/runs/link.ts';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { checkPipelineTools, letRead, type Option } from '#lib/changes/api.ts';
	import { setupBegun, setupOver } from '#lib/stores/setup.svelte.ts';
	import { serverIdentities } from '#lib/integrations/signIn.ts';

	type Step = 'plugin' | 'basics' | 'configure' | 'schedule';
	const canManage = $derived(auth.hasPermission('ingestion', 'manage'));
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
	// While a link opens the settings, the cursor goes to the first one it left open and not to the step's first field
	let filling = false;

	// A new step replaces the controls that had focus, so focus would fall to the page; move it to the step's first field instead, the way a new page would start
	$effect(() => {
		const current = step;
		if (shownStep !== null && shownStep !== current && !filling) tick().then(focusFirst);
		shownStep = current;
	});

	function focusFirst() {
		stepContent
			?.querySelector<HTMLElement>(
				'mm-search-field, mm-text-field, mm-textarea, mm-select, mm-combobox, mm-multiselect, mm-switch, mm-cron-field, mm-list, mm-checkbox, input, select, textarea, mm-button, button'
			)
			?.focus();
	}
	let plugins = $state<PluginInfo[]>([]);
	let existing = $state<Pipeline[]>([]);
	let loadingPlugins = $state(true);
	let pluginsStillLoading = $state(false);
	let pluginPollTimer: ReturnType<typeof setTimeout> | null = null;
	let pluginSearch = $state('');
	let queryOnly = $state(false);
	let foundCount = $state(0);

	let selectedPluginId = $state('');
	// Picking a plugin that isn't installed yet installs it, since its settings form comes from the plugin itself
	let installingId = $state('');
	let installError = $state('');
	let installForbidden = $state(false);
	let installFailure = $state<HTMLElement>();

	// It stands below every plugin, far from the one that was picked
	$effect(() => {
		if (!installError && !installForbidden) return;
		// Once drawn, or it would be as high as its first line
		const frame = requestAnimationFrame(() => installFailure?.scrollIntoView({ block: 'nearest' }));
		return () => cancelAnimationFrame(frame);
	});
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
	let checkTables = $state<boolean>();
	// Whether people and agents may read live data, and whether this source could let them, in the server's words
	let readLive = $state(false);
	let canRead = $state<Option | null>(null);
	let privateRepositories = $state<number[]>([]);
	// A token of its own wins over a connection, and then nothing is chosen
	let connection = $derived(
		selectedPluginId === 'github' && !config.token && typeof config.connection === 'string'
			? config.connection
			: ''
	);
	// What was chosen belongs to one connection
	$effect(() => {
		void connection;
		privateRepositories = [];
	});
	let scheduled = $state(false);
	let cronExpression = $state('');
	let cronError = $state('');

	let fieldErrors = $state<Record<string, string>>({});
	let configValidated = $state(false);
	let validating = $state(false);
	let saving = $state(false);
	let error = $state('');
	// How the source signs in, of the ways its plugin offers, and the setting that way still needs
	let signInId = $state('');
	let signInMissing = $state('');
	let identities = $state<string[]>([]);
	// Whether the steps to have the source trust Marmot are unfolded
	let stepsOpen = $state(false);
	// Whether the person has chosen credentials, which nothing found later may change
	let credentialsChosen = false;
	let awsStatus = $state<{ available: boolean; sources: string[]; error?: string } | null>(null);
	// What the link to this page filled in, for the person to check
	let filledIn = $state<string[]>([]);
	// What was filled in was pasted to Marmot on this page's own chat, and not in the link
	let fromPaste = $state(false);
	// A link chose the address, so where each secret goes is said beside it
	let addressFromLink = $state(false);
	// A link not used yet, as its plugin still has to be installed
	let link: URLSearchParams | null = null;
	// Set when the plugin would query a database it presets, which a link's source may not have
	let databaseWanted = $state(false);

	// A community plugin's private endpoints and local paths are allowed once, when the pipeline is created
	const gate = new AllowanceGate();
	let question = $state<HTMLElement>();
	let goOn = $state<HTMLElement>();
	// The registry tier of each approved community plugin, for its badge in the list
	let tiers = $state<Record<string, string>>({});

	let index = $derived(STEPS.indexOf(step));
	let selectedPlugin = $derived(plugins.find((p) => p.id === selectedPluginId) ?? null);
	let selectedReady = $derived(selectedPlugin !== null && isInstalled(selectedPlugin));
	let queryCapable = $derived(selectedPlugin?.supports_query === true);
	// A source that answers queries has its own switch, so what its tools read is left to the Tools tab
	let reads = $derived(
		!queryCapable && !!selectedPlugin?.tools?.some((t) => t.reversibility === 'read_only')
	);
	// Before the connection is filled in, a reason about it would only get in the way
	let mayRead = $derived(
		canRead && canRead.code !== 'not_allowed' && !hasRequired(selectedPlugin?.config_spec, config)
			? { allowed: false, reason: m.pipelines_read_fill() }
			: canRead
	);
	// What decides whether this source can have tools, as text so that it is asked again only when it changed
	let readQuestion = $derived(
		step === 'configure' && reads && selectedPlugin
			? JSON.stringify(
					withoutSecrets(
						configToCreate(config, selectedPlugin.config_spec),
						selectedPlugin.config_spec
					)
				)
			: ''
	);
	$effect(() => {
		const id = selectedPluginId;
		if (!readQuestion) return;
		const settings = JSON.parse(readQuestion);
		const stop = new AbortController();
		const wait = setTimeout(async () => {
			try {
				const can = await checkPipelineTools(id, settings, stop.signal);
				if (!stop.signal.aborted) canRead = can;
			} catch {
				// Saving says so if it can't be switched on
				if (!stop.signal.aborted) canRead ??= { allowed: true };
			}
		}, 200);
		return () => {
			clearTimeout(wait);
			stop.abort();
		};
	});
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
		const askedFor = selectedPluginId;
		try {
			const res = await fetchApi('/plugins/aws/credentials/status');
			if (!res.ok) return;
			awsStatus = await res.json();
			// Credentials the server already has are the simplest choice, so they start selected, unless the person has chosen by now
			if (awsStatus?.available && !credentialsChosen && selectedPluginId === askedFor) {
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
		if (plugin?.sign_in?.length) {
			identities = await serverIdentities();
			if (selectedPluginId !== pluginId) return false;
		}
		signInId = '';
		stepsOpen = false;
		credentialsChosen = false;
		filledIn = [];
		fromPaste = false;
		addressFromLink = false;
		databaseWanted = false;
		lessSafe = null;
		// The plugin's own settings start from its defaults; tags, links and filters carry over
		config = {
			...(plugin?.config_spec ? initializeConfigDefaults(plugin.config_spec) : {}),
			tags: config.tags ?? [],
			external_links: config.external_links ?? [],
			filter: config.filter ?? { include: [], exclude: [] }
		};
		fieldErrors = {};
		configValidated = false;
		answer.clear();
		awsStatus = null;
		error = '';

		// Querying is on by default for plugins that support it, for people allowed to turn it on
		const canQuery = plugin?.supports_query === true && auth.hasPermission('access', 'manage');
		queryEnabled = canQuery;
		ingestOnQuery = canQuery;
		checkTables = undefined;
		readLive = false;
		canRead = null;

		if (AWS_PLUGINS.includes(pluginId)) fetchAwsStatus();
		return true;
	}

	/** Chooses a plugin by hand, which lets go of a link to another one. */
	function pickPlugin(pluginId: string) {
		opened++;
		if (link?.get('plugin') !== pluginId) link = null;
		choosePlugin(pluginId);
	}

	/** Lays what the link says over the plugin's defaults and goes to the first step it leaves open; false when there is no link. */
	function useLink(): boolean {
		if (!link) return false;
		const spec = selectedPlugin?.config_spec ?? [];
		const said = readLink(link, spec);
		link = null;
		// What was pasted to Marmot goes in whole, as its password belongs to its address
		const pasted = assistant.pastedFor(
			selectedPluginId,
			said.config.host as string | undefined,
			said.config.port === undefined ? undefined : String(said.config.port)
		);
		fromPaste = pasted !== null;
		if (pasted) {
			const inSight = (f: ConfigField) =>
				!f.sensitive && !!assistant.pasted && holdsPassword(assistant.pasted, f.name);
			// An older version of a plugin may show or keep a setting that a password is part of
			const taken = spec.filter((f) => pasted[f.name] !== undefined && !inSight(f));
			said.config = Object.fromEntries(taken.map((f) => [f.name, pasted[f.name]]));
			said.filled = taken.map((f) => f.label);
			if (assistant.pasted?.once) assistant.pasted = null;
		}
		if (said.name)
			givenName = freeName(
				said.name,
				existing.map((p) => p.name)
			);
		if (said.cron) {
			cronExpression = said.cron;
			scheduled = true;
		}
		filledIn = [
			...(said.name ? [m.pipelines_name_label()] : []),
			...said.filled,
			// The paste said nothing of a schedule
			...(said.cron && !fromPaste ? [m.pipelines_schedule_label()] : [])
		];
		addressFromLink = said.filled.length > 0;
		if (!addressFromLink) {
			step = 'basics';
			return true;
		}
		config = { ...config, ...said.config };
		const preset = selectedPlugin?.config_spec?.find((f) => f.name === 'query_database')?.default;
		if (preset && !said.config.query_database) {
			config.query_database = '';
			databaseWanted = true;
		}
		detectSourceType(selectedPlugin?.config_spec, config);
		step = 'configure';
		focusFirstEmpty();
		return true;
	}

	// Counts the links opened and plugins picked, so an answer that arrives late does not overwrite a newer choice
	let opened = 0;
	let loaded: Promise<unknown> | undefined;
	/** The address without the settings a link put in it, while going there. */
	let cleaned = '';

	/** Starts the form from the page's address. A plugin that isn't installed is only installed at once for a link inside Marmot, as anyone can write one outside it. */
	async function openLink(url: URL, inside: boolean) {
		// Links such as the gallery and the Query page's empty state can preselect a plugin or the querying filter
		const params = new URLSearchParams(url.searchParams);
		if (params.get('query') === '1') queryOnly = true;
		const settings = settingsIn(params);
		if (settings.length > 0) {
			const kept = new URL(url.href);
			for (const key of settings) kept.searchParams.delete(key);
			cleaned = kept.href;
			// Going there rather than replacing the address, as that keeps the old one in the history entry
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own address
			await goto(kept, { replace: true, reset: false });
		}
		const pluginId = params.get('plugin');
		const foundId = params.get('found');
		if (!(pluginId || foundId) || !canManage) return;
		const turn = ++opened;
		if (foundId) {
			const [listed] = await Promise.all([listSuggestions().catch(() => null), loaded]);
			const picked = listed?.suggestions.find((s) => s.id === foundId);
			const plugin = plugins.find((p) => p.id === picked?.plugin_id);
			if (turn === opened && picked && plugin && (inside || isInstalled(plugin)))
				await startFrom(picked);
			return;
		}
		if (!pluginId) return;
		await loaded;
		if (turn !== opened) return;
		startOver();
		const plugin = plugins.find((p) => p.id === pluginId);
		if (!plugin) return;
		link = params;
		if (!inside && !isInstalled(plugin)) {
			selectedPluginId = pluginId;
			pluginSearch = plugin.name;
			return;
		}
		if ((await choosePlugin(pluginId)) && turn === opened) useLink();
	}

	/** Opens the form on what was found, as a link to it would, so that only what Marmot cannot see is left to fill in. Nothing of a source filled in before goes along, or its password would go to another address. */
	async function startFrom(found: SourceSuggestion) {
		startOver();
		const turn = ++opened;
		const settings = Object.entries(found.config).map(([k, v]) => [`set.${k}`, String(v)]);
		link = new URLSearchParams([
			['plugin', found.plugin_id],
			// A file's path is no name for a pipeline
			['name', found.seen.kind === 'file' ? found.plugin_id : found.seen.name],
			['schedule', 'daily'],
			...settings
		]);
		if ((await choosePlugin(found.plugin_id)) && turn === opened) {
			useLink();
			filledIn = [];
		}
	}

	/** Empties the form for another link. */
	function startOver() {
		step = 'plugin';
		// It may be a connection with its password
		pluginSearch = '';
		link = null;
		selectedPluginId = '';
		installError = '';
		installForbidden = false;
		givenName = null;
		nameError = '';
		description = '';
		owner = null;
		config = { tags: [], external_links: [], filter: { include: [], exclude: [] } };
		signInId = '';
		scheduled = false;
		cronExpression = '';
		cronError = '';
		filledIn = [];
		addressFromLink = false;
		error = '';
		gate.reset();
	}

	// What the button in a failed test changed, for the address it was pressed for and no other
	let lessSafe: { setting: string; before: ConfigObject[string]; at: string } | null = null;
	const whereTo = () => JSON.stringify([addressIn(config), config.port]);

	function takeBackLessSafe() {
		if (lessSafe) {
			const [holder, name] = holderOf(config, lessSafe.setting);
			holder[name] = lessSafe.before;
		}
		lessSafe = null;
	}

	const answer = new ConnectionAnswer(
		// A source that trusts Marmot knows the pipeline by its name
		() => (config.audience ? `${selectedPluginId} ${name.trim()}` : selectedPluginId),
		() => config
	);
	let testing = $derived(answer.running);
	let found = $state<HTMLElement>();

	function onConfigEdit(path: string) {
		if (lessSafe?.setting === path) lessSafe = null;
		else if (lessSafe && lessSafe.at !== whereTo()) takeBackLessSafe();
		if (fieldErrors[path]) {
			const next = { ...fieldErrors };
			delete next[path];
			fieldErrors = next;
		}
		if (path === 'audience' || path.split('.')[0] === 'credentials') credentialsChosen = true;
		configValidated = false;
		gate.reset();
		detectSourceType(selectedPlugin?.config_spec, config);
	}

	/** Points at what the way to sign in still needs; false when it has everything. */
	function stopsAtSignIn(): boolean {
		if (!signInMissing) return false;
		const field = fieldLabel(selectedPlugin?.config_spec, signInMissing) ?? signInMissing;
		fieldErrors = { [signInMissing]: m.signin_needed({ field }) };
		focusField(signInMissing);
		return true;
	}

	async function runConnectionTest(trusting = false) {
		if (!selectedPlugin || (step === 'configure' && stopsAtSignIn())) return;
		// Where the pipeline is about to be created it is the same short look as before creating one
		const creates = step === 'schedule';
		const here = onStep.signal;
		const asked = answer.ask();
		if (creates) checking = 'found';
		// Trusting keeps the certificate on the page until its test answers, so the button pressed does not vanish
		if (!trusting) answer.clear();
		error = '';
		try {
			const tested = configToCreate(config, selectedPlugin.config_spec);
			const res = creates
				? await testConnection(
						selectedPluginId,
						withoutDetails(selectedPlugin.config_spec, tested),
						{
							name: name.trim(),
							signal: AbortSignal.any([AbortSignal.timeout(LOOK_WAIT), asked.signal])
						}
					)
				: await testConnection(selectedPluginId, tested, {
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
				const unshown = unshownErrors(res.errors, selectedPlugin?.config_spec);
				answer.give(
					asked,
					null,
					unshown.length
						? m.pipelines_test_invalid_unshown({ details: unshown.join(' ') })
						: m.pipelines_test_invalid()
				);
				return;
			}
			answer.give(asked, trustedHere.show(res.result, tested, selectedPluginId));
			if (res.result?.identity_refused) stepsOpen = true;
		} catch (e) {
			if (!answer.belongs(asked)) return;
			if (e instanceof DOMException && e.name === 'TimeoutError')
				answer.give(asked, {
					succeeded: false,
					timed_out: true,
					duration_ms: LOOK_WAIT,
					assets: 0,
					tables: 0,
					lineage: 0
				});
			else answer.give(asked, null, e instanceof Error ? e.message : m.pipelines_test_error());
		} finally {
			answer.end(asked);
			if (answer.belongs(asked)) bringIntoView(() => found);
			if (!here.aborted) checking = '';
		}
	}

	const trustedHere = new TrustedHere();
	const presses = new Presses();

	// One press trusts a certificate nobody vouched for before. The test that follows must meet the same one, and nothing is kept until the pipeline is saved
	async function trustCertificate(fingerprint: string) {
		if (testing || saving || !presses.counts()) return;
		const { shown } = answer;
		trustedHere.trust(fingerprint, selectedPluginId);
		config[CERTIFICATE_FIELD] = fingerprint;
		onConfigEdit(CERTIFICATE_FIELD);
		answer.keep(shown);
		const here = onStep.signal;
		await runConnectionTest(true);
		// Creating the pipeline was waiting for this
		if (
			step === 'schedule' &&
			!here.aborted &&
			(answer.result?.succeeded || answer.result?.timed_out)
		)
			create();
	}

	// One press gives up the protection the server lacks, for this source only, and tests again
	async function acceptLessSafe(change: LessSafeSetting) {
		if (testing || saving || !presses.counts()) return;
		const { shown } = answer;
		const [holder, name] = holderOf(config, change.setting);
		const before = holder[name];
		holder[name] = change.value;
		onConfigEdit(change.setting);
		lessSafe = { setting: change.setting, before, at: whereTo() };
		answer.keep(shown);
		const here = onStep.signal;
		await runConnectionTest(true);
		// It was not that setting, so giving the protection up brought nothing
		if (answer.result?.succeeded === false && answer.result.error === shown?.result?.error) {
			takeBackLessSafe();
			answer.keep();
		}
		if (
			step === 'schedule' &&
			!here.aborted &&
			(answer.result?.succeeded || answer.result?.timed_out)
		)
			create();
	}

	// Ends as someone goes to another step or starts to leave, so that nothing goes on to create what they went back to change or left behind. The page lives on until the next one has loaded, or when they stay after all, and what is pressed then counts again
	let onStep = new AbortController();
	function endVisit() {
		onStep.abort();
		checking = '';
		onStep = new AbortController();
	}
	$effect(() => {
		// The last step opens with what an earlier test turned down
		if (step === 'schedule') bringIntoView(() => found);
		return endVisit;
	});
	beforeNavigate(endVisit);

	// How long creating a pipeline waits for a look at the connection. A server says at once what is certain
	const LOOK_WAIT = 5_000;
	// Where the words that the connection is checked stand: beside the button pressed, at the foot of the page or in what a test found
	let checking = $state<'' | 'foot' | 'found'>('');

	// Shows a certificate nobody vouches for, a server without the encryption asked for or a login turned down before the pipeline is saved, since a saved password would have to be entered again to change that later. It is shown once: creating again goes ahead without it, and so does a server that does not answer
	async function stopsAtTest(cleaned: ConfigObject): Promise<boolean> {
		const here = onStep.signal;
		if (answer.seen) return false;
		const asked = answer.ask();
		checking = 'foot';
		try {
			const res = await testConnection(
				selectedPluginId,
				withoutDetails(selectedPlugin?.config_spec, cleaned),
				{
					name: name.trim(),
					signal: AbortSignal.any([AbortSignal.timeout(LOOK_WAIT), here, asked.signal])
				}
			);
			const result = res.result;
			if (
				!result?.certificate &&
				!result?.less_safe &&
				!result?.identity_refused &&
				!refusedLogin(result)
			)
				return false;
			answer.give(asked, trustedHere.show(result, cleaned, selectedPluginId));
			if (result?.identity_refused) stepsOpen = true;
			bringIntoView(() => found);
			return true;
		} catch {
			return false;
		} finally {
			answer.end(asked);
			if (!here.aborted) {
				checking = '';
				if (!answer.seen) answer.see(asked);
			}
		}
	}

	function showSteps() {
		stepsOpen = true;
		goToSetting('sign_in_steps');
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
		filling = true;
		await tick();
		filling = false;
		// What stands above the settings has its height only once it is drawn
		await new Promise(requestAnimationFrame);
		for (const f of selectedPlugin?.config_spec ?? []) {
			const isSecret = f.sensitive || f.type === 'password';
			const isNeeded = f.required || (databaseWanted && f.name === 'query_database');
			if (!(isSecret || isNeeded) || config[f.name]) continue;
			const el = document.querySelector<HTMLElement>(`[data-field-path="${CSS.escape(f.name)}"]`);
			// Settings in a closed section are there but can't be typed in
			if (!el?.checkVisibility()) continue;
			// No further than needed, as scrolling hides what the link filled in
			el.focus({ preventScroll: true });
			el.scrollIntoView({ block: 'nearest' });
			return;
		}
		// Nothing is left to fill in, so checking starts at the first setting
		const first = stepContent?.querySelector<HTMLElement>('[data-field-path]');
		first?.focus({ preventScroll: true });
		first?.scrollIntoView({ block: 'nearest' });
	}

	async function validateConfig(): Promise<boolean> {
		if (!selectedPlugin) return false;
		if (databaseWanted && queryCapable && queryEnabled && !config.query_database) {
			fieldErrors = { query_database: m.pipelines_link_database_needed() };
			focusField('query_database');
			return false;
		}
		if (stopsAtSignIn()) return false;
		validating = true;
		fieldErrors = {};
		error = '';
		try {
			const res = await fetchApi('/ingestion/validate', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					plugin_id: selectedPluginId,
					config: configToCreate(config, selectedPlugin.config_spec)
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
			if (!useLink()) step = 'basics';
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
			if (saving || !presses.counts()) return;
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
		const focused = document.activeElement;
		let stopped = false;
		try {
			const cleaned = configToCreate(config, selectedPlugin?.config_spec);
			const here = onStep.signal;
			// The look starts the plugin, so a community plugin's question comes first
			stopped = !(await gate.check(name.trim(), selectedPluginId, cleaned));
			if (stopped)
				bringIntoView(
					() => question,
					() => goOn
				);
			if (stopped || here.aborted) return;
			stopped = await stopsAtTest(cleaned);
			if (stopped || here.aborted) return;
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
					ingest_on_query: queryCapable && queryEnabled && ingestOnQuery,
					check_tables: queryEnabled && selectedPlugin?.checks_tables ? checkTables : undefined
				})
			});
			if (!res.ok) {
				const data = await res.json().catch(() => ({}));
				throw new Error(data.error || m.pipelines_error_create());
			}
			if (fromPaste) assistant.pasted = null;
			const created: { id?: string } = await res.json().catch(() => ({}));

			if (created.id && readLive && mayRead?.allowed)
				await letRead(created.id, connection ? privateRepositories : undefined).catch((e) =>
					toasts.error(m.pipelines_read_failed({ reason: e instanceof Error ? e.message : '' }))
				);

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

			if (settingUp) goto(resolve('/'));
			else goto(created.id ? resolve('/runs/[id]', { id: created.id }) : resolve('/runs'));
		} catch (e) {
			error = e instanceof Error ? e.message : m.pipelines_error_create();
		} finally {
			saving = false;
			if (stopped) focusAgain(focused);
		}
	}

	/** Puts the cursor back where it was before the form was locked, as a locked field or button loses it and the next press of a key would do nothing. */
	async function focusAgain(el: Element | null) {
		await tick();
		if (el && 'updateComplete' in el) await el.updateComplete;
		if (document.activeElement === document.body && el instanceof HTMLElement)
			el.focus({ preventScroll: true });
	}

	onMount(() => {
		if (!get(encryptionConfigured)) {
			toasts.error(m.pipelines_error_encryption_not_configured());
			goto(resolve('/runs'), { replace: true });
			return;
		}
		start();
	});
	onAccessChange(start);

	function start() {
		if (!canManage || loaded) return;
		fetchTiers();
		// The pipelines there are say which name is free
		loaded = Promise.all([fetchPlugins(), fetchExisting()]);
	}

	// Someone setting up a new Marmot goes back to the next step, and to what is being read
	let fromHome = $state(false);
	let settingUp = $derived(fromHome && setupBegun.value && !setupOver.value);

	afterNavigate(({ type, from, to }) => {
		if (from?.route.id !== '/pipelines/new') fromHome = from?.route.id === '/';
		// Without access there is nothing to load, and the address is cleaned all the same
		if (!to || (canManage && !loaded)) return;
		if (to.url.href === cleaned) {
			cleaned = '';
			return;
		}
		openLink(to.url, type === 'link' || type === 'goto');
	});

	onDestroy(() => {
		if (pluginPollTimer) clearTimeout(pluginPollTimer);
	});
</script>

<svelte:head>
	<title>{m.pipelines_new_pipeline()}</title>
</svelte:head>

{#snippet fromLink()}
	{#if filledIn.length > 0}
		<mm-callout
			tone="info"
			compact
			heading={(fromPaste ? m.pipelines_paste_filled : m.pipelines_link_filled)({
				settings: formatList(filledIn)
			})}
		></mm-callout>
	{/if}
{/snippet}

{#snippet tested()}
	<ConnectionTestCallout
		result={answer.result}
		error={answer.error}
		counts={answer.counts}
		bind:found
		spec={selectedPlugin?.config_spec}
		ongoto={goToSetting}
		certificateField={certificateField(selectedPlugin?.config_spec, config)}
		testing={testing || saving}
		creates={step === 'schedule'}
		checking={checking === 'found'}
		ontrust={trustCertificate}
		onlesssafe={acceptLessSafe}
		provider={selectedPlugin?.name}
		onsteps={showSteps}
	/>
{/snippet}

<div class="mm-stack" style="max-inline-size: 72rem">
	<mm-page-header heading={m.pipelines_new_pipeline()}></mm-page-header>

	{#if canManage}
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
				if (e.detail.value !== 'plugin' && useLink()) return;
				step = e.detail.value as Step;
			}}
		>
			<mm-step
				value="plugin"
				label={stepLabels.plugin}
				description={index > 0 ? (selectedPlugin?.name ?? '') : ''}
			></mm-step>
			<mm-step value="basics" label={stepLabels.basics} description={index > 1 ? name : ''}
			></mm-step>
			<mm-step
				value="configure"
				label={stepLabels.configure}
				description={index > 2 && configValidated
					? answer.result?.succeeded
						? m.pipelines_step_connection_tested()
						: m.pipelines_step_settings_checked()
					: ''}
				error={step === 'configure' &&
					(Object.keys(fieldErrors).length > 0 ||
						(answer.result !== null &&
							!answer.result.succeeded &&
							!answer.result.timed_out &&
							(!answer.result.certificate || answer.result.certificate.changed)))}
			></mm-step>
			<mm-step value="schedule" label={stepLabels.schedule}></mm-step>
		</mm-stepper>

		<form
			class="mm-split"
			style="gap: var(--space-12)"
			aria-label={m.pipelines_form_label({ step: stepLabels[step] })}
			novalidate
			{@attach presses.watch}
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
									oninput={(e: Event) =>
										(pluginSearch = (e.currentTarget as HTMLInputElement).value)}
									onmm-search={(e: CustomEvent<{ value: string }>) => {
										e.preventDefault();
										if (shownPlugins.length === 1) pickPlugin(shownPlugins[0].id);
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
							<FoundSources
								search={pluginSearch}
								allows={(id) =>
									plugins.some((p) => p.id === id && (!queryOnly || p.supports_query))}
								onconnect={startFrom}
								bind:count={foundCount}
							/>
							{#if loadingPlugins && plugins.length === 0}
								<mm-skeleton count={6}></mm-skeleton>
							{:else if shownPlugins.length === 0 && foundCount > 0}
								<!-- What was found is the answer -->
							{:else if shownPlugins.length === 0}
								<mm-empty-state
									compact
									heading={m.plugins_gallery_no_match_heading()}
									description={m.plugins_gallery_no_match_body()}
								></mm-empty-state>
							{:else}
								{#if foundCount > 0}
									<mm-text variant="label" block>{m.pipelines_all_plugins()}</mm-text>
								{/if}
								<mm-list aria-label={m.pipelines_available_plugins_aria()}>
									{#each shownPlugins as p (p.id)}
										<mm-list-item
											interactive
											selected={p.id === selectedPluginId}
											secondary={isCommunityId(p.id) ? undefined : p.description}
											onmm-activate={() => pickPlugin(p.id)}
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
												<span slot="badges">
													<mm-tag>{m.plugins_state_not_installed()}</mm-tag>
												</span>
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
									bind:this={installFailure}
									compact
									heading={m.common_no_access_heading({
										thing: m.pipelines_install_no_access_thing()
									})}
									description={m.common_no_access_body()}
								></mm-empty-state>
							{:else if installError}
								<mm-callout
									bind:this={installFailure}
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
							{@render fromLink()}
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
						{#if queryCapable || reads}
							<QueryAccessSection
								bind:queryEnabled
								bind:ingestOnQuery
								bind:checkTables
								checkable={selectedPlugin?.checks_tables}
								bills={selectedPluginId === 'bigquery'}
								joins={findsJoins(selectedPluginId)}
								{reads}
								bind:readLive
								canRead={mayRead}
								{connection}
								bind:privateRepositories
							/>
						{/if}
						{@render fromLink()}
						{@render tested()}
						{#if selectedPlugin?.config_spec && selectedPlugin.config_spec.length > 0}
							<ConfigFields
								pluginId={selectedPluginId}
								spec={selectedPlugin.config_spec}
								bind:config
								{fieldErrors}
								{awsStatus}
								fromLink={addressFromLink}
								toolsOpen={readLive && mayRead?.allowed}
								onedit={onConfigEdit}
								signIn={selectedPlugin.sign_in}
								{identities}
								bind:signInId
								bind:signInMissing
								bind:stepsOpen
								pluginName={selectedPlugin.name}
								pipelineName={name}
							/>
						{:else}
							<mm-text block variant="dense" tone="secondary">
								{m.pipelines_no_config_hint()}
							</mm-text>
						{/if}
					</div>
				{:else}
					{#if answer.error || (answer.result && !answer.result.succeeded && !answer.result.timed_out)}
						<div {@attach presses.first(answer.result ?? answer.error)}>{@render tested()}</div>
					{/if}
					<ScheduleFields
						bind:cronExpression
						bind:scheduled
						bind:config
						{cronError}
						locked={testing || saving}
					/>
				{/if}

				{#if step === 'schedule' && gate.needs}
					<div bind:this={question} {@attach presses.first(gate.needs)}>
						<AllowanceConfirm needs={gate.needs} />
					</div>
				{/if}

				<hr class="mm-rule" />
				<div class="mm-cluster">
					<mm-button variant="ghost" href={settingUp ? resolve('/') : resolve('/runs')}>
						{m.common_cancel()}
					</mm-button>
					<span class="mm-push"></span>
					<span class="mm-caption" role="status">
						{checking === 'foot' ? m.pipelines_checking_connection() : ''}
					</span>
					{#if index > 0}
						<mm-button variant="secondary" icon="arrow-back" onclick={back}>
							{m.common_back()}
						</mm-button>
					{/if}
					<mm-button
						bind:this={goOn}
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

			<aside
				class="mm-stack"
				style="--mm-gap: var(--space-4)"
				aria-label={m.pipelines_help_label()}
			>
				{#if step === 'schedule'}
					<mm-heading level={2} variant="heading-sm">{m.pipelines_when_created()}</mm-heading>
					<mm-description-list layout="stacked">
						<mm-description term={m.pipelines_first_run()}>
							{m.pipelines_first_run_now()}
						</mm-description>
						{#if answer.result?.succeeded && answer.counts}
							<mm-description term={m.pipelines_tables_visible()}>
								{formatNumber(answer.result.tables)}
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
	{:else}
		<NoAccess thing={m.pipelines_no_access_thing()} />
	{/if}
</div>

<style>
	/* On a narrow screen four names side by side break into single letters, so only the step in hand shows its own. Screen readers still read them all */
	@container (max-width: 40rem) {
		mm-step:not([state='current'])::part(label),
		mm-step:not([state='current'])::part(description) {
			position: absolute;
			inline-size: 1px;
			block-size: 1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
		:global(mm-step[state='current']) {
			min-width: max-content;
		}
	}
</style>
