<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import '@marmotdata/elements/radio-group.js';
	import { tick } from 'svelte';
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import {
		createModel,
		foundModels,
		offeredModels,
		updateModel,
		suggestLocation,
		testModelInput,
		ModelApiError,
		type FoundModel,
		type LocationSuggestion,
		type ModelConnection,
		type ModelConnectionInput,
		type ModelLocation,
		type ModelProtocol,
		type OfferedModels,
		type SensitiveDataState
	} from '#lib/models/api.ts';
	import {
		defaultPrices,
		nameFor,
		shownName,
		onLocalhost,
		onThisMachine,
		startingContext,
		withScheme
	} from '#lib/models/form.ts';
	import { locationName, locations } from '#lib/models/location.ts';
	import {
		addressFor,
		chooseRunner,
		noService,
		originOf,
		privateDataOf,
		protocolOf,
		providerOf,
		providers,
		ruleWithholds,
		runnerOf,
		runsAt,
		strictOn,
		typeKey,
		type Runner,
		type Service
	} from '#lib/models/providers.ts';
	import { permits } from '#lib/models/sensitive.ts';

	// Adds a model or edits one. It asks who runs the model and then for what only the person knows, and works out the rest, which the fold shows for the few who want to set it. A stored API key is never sent to the browser: typing a new one replaces it.

	let {
		models,
		rule,
		onSaved
	}: {
		models: ModelConnection[];
		/** Where sensitive data may go, once known. */
		rule: SensitiveDataState | null | undefined;
		onSaved: (saved: ModelConnection, added: boolean) => void;
	} = $props();

	const MIN_CONTEXT = 32768;

	let dialog = $state<MmDialog>();
	let editing = $state<ModelConnection | null>(null);
	let name = $state('');
	let service = $state<Service>(noService);
	let contextTokens = $state('');
	let maxOutputTokens = $state('');
	let effort = $state('');
	let inputPrice = $state('');
	let outputPrice = $state('');
	let cachedPrice = $state('');
	// Undefined while it is being asked for, and null when nobody could tell
	let suggestion = $state<LocationSuggestion | null>();
	let removeKey = $state(false);
	let more = $state(false);
	let opened = $state(false);

	let errors = $state<Record<string, string>>({});
	let saving = $state(false);
	// Why the model as it stands in the form does not work. It can be saved all the same, since its server may only be off
	let problem = $state('');
	let tried = $state(false);
	let form = $state<HTMLFormElement>();
	let outcome = $state<HTMLElement>();
	let saveButton = $state<HTMLElement>();

	let protocol = $derived(protocolOf(service));
	let hosted = $derived(providerOf(service.runner));
	let address = $derived(withScheme(service.baseURL));
	// What was given for one company says nothing of the next: the key, where it runs and what it may have
	let moved = $derived(
		!!editing && (editing.base_url !== address || editing.protocol !== protocol)
	);
	let keyStored = $derived(!!editing?.has_api_key && !moved);

	// What the service at the address says it has, so nobody has to know a model's exact name
	let offered = $state<OfferedModels | null>(null);
	// The model filled in from it, which another answer may replace. One that was typed or picked stays
	let guessed = $state('');
	// The service gave no answer at all, so the name of the model is typed
	let unlisted = $state(false);
	let asking: AbortController | null = null;
	let asked = '';
	let answer: Promise<void> = Promise.resolve();
	// The service that took the key as it stands in the form
	let took: string | undefined;
	let timer: ReturnType<typeof setTimeout>;
	let modelField = $state<HTMLElement>();

	/** Takes who runs the model, which someone chose or their key told, and forgets what was asked of whoever did before. */
	function take(next: Service) {
		if (next.runner !== service.runner) {
			asking?.abort();
			offered = null;
			unlisted = false;
			guessed = asked = '';
			contextTokens = maxOutputTokens = effort = '';
			inputPrice = outputPrice = cachedPrice = '';
			removeKey = false;
		}
		service = next;
	}

	/** Asks which models the service has. A half-typed address never gets the key: with one in the form, the address is asked only once it is left. */
	function askFor(delay: number) {
		clearTimeout(timer);
		timer = setTimeout(askNow, delay);
	}

	function askNow() {
		clearTimeout(timer);
		// A key one service took is not for the next
		if (took !== undefined && took !== originOf(service)) {
			service.apiKey = '';
			took = undefined;
		}
		const at = addressFor(service);
		const api_key = service.apiKey.trim() || undefined;
		const to = at && { ...at, api_key, id: editing?.id };
		if (!opened || JSON.stringify(to) === asked) return;
		asking?.abort();
		asked = JSON.stringify(to) ?? '';
		offered = null;
		if (!to || (hosted && !api_key && !keyStored)) return;
		const stop = (asking = new AbortController());
		const origin = originOf(service);
		answer = offeredModels(to, stop.signal)
			.then((found) => {
				if (stop.signal.aborted) return;
				if (api_key && found.models.length) took = origin;
				// The field changes into a list, which would take the cursor from someone typing in it
				const here = !!modelField?.contains(document.activeElement);
				offered = here && service.model.trim() ? { ...found, models: [] } : found;
				if (!service.model.trim() || service.model === guessed)
					service.model = guessed = found.suggested ?? '';
				if (here && offered.models.length)
					void tick().then(() => modelField?.querySelector('mm-combobox')?.focus());
			})
			.catch(() => {
				// Then the name is typed, and saving says what is wrong with the address or the key
				if (!stop.signal.aborted) unlisted = true;
			});
	}

	// A model that already runs on Marmot's machine, so the first one needs no typing
	let found = $state<FoundModel[]>([]);
	let usable = $derived(found.filter((f) => !f.too_small));
	let tooSmall = $derived(usable.length ? undefined : found.find((f) => f.too_small));
	const own = ['localhost', '127.0.0.1', '[::1]'].includes(window.location.hostname);
	let looking: AbortController | null = null;

	// What to suggest for Ollama, which from inside a container is not localhost
	let suggested = $state<string>(m.models_base_url_placeholder());
	let contained = $state(false);
	const CONTAINER_DOCS =
		'https://marmotdata.io/docs/Configure/models#reach-ollama-from-a-container';

	function look() {
		looking?.abort();
		found = [];
		if (editing) return;
		const stop = (looking = new AbortController());
		foundModels(stop.signal)
			.then((f) => {
				if (stop.signal.aborted) return;
				suggested = f.ollama_address || suggested;
				contained = !!f.in_container;
				// Nothing moves under someone who has begun to type
				if (!service.runner && !service.apiKey) found = f.models;
			})
			.catch(() => {}); // Then the address is typed
	}

	/** What to do about a window too small for Marmot, in the terms of the program that serves the model. */
	function raiseWindow(service: string | undefined, model: string, served: number) {
		const say =
			service === 'llama.cpp'
				? m.models_window_small_llama
				: service === 'LM Studio'
					? m.models_window_small_lmstudio
					: m.models_window_small;
		return say({ model, served, min: MIN_CONTEXT });
	}

	async function use(f: FoundModel) {
		if (saving) return;
		// A key typed for another service is not for this one
		take({ ...noService, runner: 'own', baseURL: f.base_url, model: f.model });
		errors = {};
		problem = '';
		tried = typing = false;
		found = [];
		if (!f.here) return askNow();
		await save();
	}

	// Said once the field is left, not to someone still typing
	let typing = $state(false);
	let blamed = $derived(typing ? undefined : offered?.problem);
	let unheard = $derived(contained && blamed === 'no_answer' && onThisMachine(address));

	let servedContext = $derived(
		offered?.models.find((o) => o.id === service.model.trim())?.context_tokens ?? 0
	);
	let efforts = $derived(
		protocol === 'anthropic' ? ['low', 'medium', 'high', 'xhigh', 'max'] : ['low', 'medium', 'high']
	);

	const effortLabel: Record<string, () => string> = {
		low: m.models_effort_low,
		medium: m.models_effort_medium,
		high: m.models_effort_high,
		xhigh: m.models_effort_xhigh,
		max: m.models_effort_max
	};

	// Where it runs, unless someone has corrected that for this address
	let corrected = $state<{ at: string; where: ModelLocation | '' } | null>(null);
	let at = $derived(protocol + ' ' + address);
	let location = $derived.by((): ModelLocation | '' => {
		if (corrected?.at === at) {
			if (corrected.where) return corrected.where;
		} else if (editing && !moved) {
			// What was said of a local model does not hold for a hosted one behind the same address
			const other =
				editing.location === 'local' &&
				editing.model !== service.model.trim() &&
				suggestion?.location_suggested === 'external';
			if (!other) return editing.location ?? '';
		}
		return runsAt(service.runner, suggestion);
	});

	let wondering = '';
	let wonder: Promise<void> = Promise.resolve();
	let looksAt = $derived(
		opened && (address || hosted)
			? JSON.stringify({ base_url: address, model: service.model.trim() })
			: ''
	);
	function askWhere() {
		if (!looksAt || looksAt === wondering) return;
		const now = (wondering = looksAt);
		wonder = suggestLocation(JSON.parse(now), AbortSignal.timeout(5000), '')
			.catch(() => null)
			.then((s) => {
				if (now === wondering) suggestion = s;
			});
	}
	let lookedAt = '';
	$effect(() => {
		const next = looksAt && address + ' ';
		// Another model at the same address changes what is suggested at most, so nothing goes and comes back
		if (!next || next !== lookedAt) suggestion = undefined;
		lookedAt = next;
		if (!looksAt) wondering = '';
		else if (looksAt !== wondering) {
			const wait = setTimeout(askWhere, 300);
			return () => clearTimeout(wait);
		}
	});

	// Somebody said where it runs, so that is no guess
	let said = $derived(corrected?.at === at && !!corrected.where);
	// Whether private data is kept from the model. Nothing is asked of one that is clearly local, whose box waits in the fold
	let withhold = $state(false);
	let touched = $state(false);
	let box = $state<HTMLElement>();
	let allowed = $derived(rule?.allowed);
	let asksPrivate = $derived.by(() => {
		if (!service.runner) return false;
		if (editing?.private_data === 'withheld') return true;
		if (!location) return !!editing || service.runner !== 'own' || withhold;
		return location !== 'local' || suggestion?.location_reason_code === 'hosted_behind_local';
	});
	let locked = $derived(ruleWithholds(allowed, location));
	// A tick holds until somebody takes it back or says where the model runs: a guess never undoes it
	let keeps = $derived(withhold && (touched || !said));
	$effect(() => {
		if (opened && keeps && location === 'local' && !asksPrivate) more = true;
	});
	let privateData = $derived(
		(asksPrivate || keeps) && !locked
			? privateDataOf({ withhold, touched, editing, moved, allowed, location })
			: undefined
	);
	// Said where the box alone would promise too much
	let partly = $derived(
		rule?.untraced === 'allowed' &&
			(locked || withhold) &&
			(privateData ?? editing?.private_data) !== 'withheld'
	);

	// Under a stricter rule being local is what lets private data through, so a guess of that is said
	let countsLocal = $derived(
		location === 'local' && !said && (!editing || moved) && !keeps && strictOn(allowed)
	);

	let known = $derived(defaultPrices(location, suggestion ?? null));

	/** Opens the dialog empty to add a model, or filled in from conn to edit it, with what was wrong at its last test. A model picked elsewhere from those found is used as if pressed here. */
	export function open(conn: ModelConnection | null, picked?: FoundModel) {
		const number = (n: number | undefined) => (n == null ? '' : String(n));
		editing = conn;
		name = conn?.name ?? '';
		service = conn
			? {
					...noService,
					runner: runnerOf(conn),
					baseURL: conn.base_url,
					format: conn.protocol,
					model: conn.model
				}
			: noService;
		contextTokens = number(conn?.context_tokens);
		maxOutputTokens = number(conn?.max_output_tokens || undefined);
		effort = conn?.effort ?? '';
		inputPrice = number(conn?.input_price_per_mtok);
		outputPrice = number(conn?.output_price_per_mtok);
		cachedPrice = number(conn?.cached_input_price_per_mtok);
		corrected = null;
		suggestion = undefined;
		wondering = '';
		withhold =
			!!conn && conn.private_data !== 'allowed' && !permits(rule?.allowed ?? 'per_model', conn);
		touched = false;
		more = false;
		removeKey = false;
		errors = {};
		problem = conn?.last_test_ok === false ? (conn.last_test_message ?? '') : '';
		tried = false;
		offered = null;
		took = undefined;
		guessed = asked = '';
		typing = unlisted = false;
		opened = true;
		dialog?.show();
		if (conn) askNow();
		look();
		if (picked) void use(picked);
	}

	function price(value: string): number | undefined {
		const v = value.trim();
		return v === '' ? undefined : Number(v);
	}

	function input(): ModelConnectionInput {
		const others = models.filter((c) => c.id !== editing?.id).map((c) => c.name);
		const out: ModelConnectionInput = {
			name: name.trim() || nameFor(service.model, others),
			protocol,
			base_url:
				offered?.models.length && address !== editing?.base_url ? offered.base_url : address,
			model: service.model.trim(),
			context_tokens: Number(contextTokens) || startingContext(servedContext) || MIN_CONTEXT,
			max_output_tokens: Number(maxOutputTokens) || 0,
			effort: efforts.includes(effort) ? effort : '',
			input_price_per_mtok: price(inputPrice),
			output_price_per_mtok: price(outputPrice),
			cached_input_price_per_mtok: price(cachedPrice),
			location: location || (editing ? undefined : 'external'),
			private_data: privateData
		};
		if (service.apiKey.trim()) out.api_key = service.apiKey.trim();
		else if (removeKey) out.clear_api_key = true;
		return out;
	}

	function check(): boolean {
		const next: Record<string, string> = {};
		if (!service.runner) next.runner = m.models_error_runner();
		else if (!addressFor(service)) next.base_url = m.models_error_base_url();
		else if (hosted && !service.apiKey.trim() && !keyStored && (!editing || moved))
			next.api_key = m.models_error_key_needed();
		// With the address or a key the model may fill itself in
		else if (!service.model.trim() && !offered?.problem) next.model = m.models_error_model();
		if (!next.model && !contextTokens && servedContext && servedContext < MIN_CONTEXT)
			next.model = m.models_error_context_small({ min: MIN_CONTEXT });
		if (contextTokens && Number(contextTokens) < MIN_CONTEXT)
			next.context_tokens = m.models_error_context_small({ min: MIN_CONTEXT });
		if (!!inputPrice.trim() !== !!outputPrice.trim() || (cachedPrice.trim() && !inputPrice.trim()))
			next[inputPrice.trim() ? 'output_price_per_mtok' : 'input_price_per_mtok'] =
				m.models_error_both_prices();
		errors = next;
		return Object.keys(next).length === 0 && !!service.model.trim();
	}

	let folded = $derived(hosted ? ['base_url'] : []);
	const SHOWN = ['runner', 'base_url', 'model', 'api_key'];

	/** Brings what was found into view, since the form can be longer than the window. */
	async function reveal() {
		if (Object.keys(errors).some((f) => !SHOWN.includes(f) || folded.includes(f))) more = true;
		await tick();
		if (problem && opened) return outcome?.focus();
		const wrong = [
			...(form?.querySelectorAll<HTMLElement & { error?: string }>(
				'mm-radio-group, mm-text-field, mm-combobox, mm-number-field, mm-select'
			) ?? [])
		].find((f) => f.error);
		wrong?.scrollIntoView({ block: 'nearest' });
		wrong?.focus();
	}

	// What a test depends on. A new name or price needs none
	const connects = (c: ModelConnectionInput | ModelConnection) =>
		JSON.stringify([c.protocol, c.base_url, c.model, c.context_tokens]);

	async function save(e?: Event) {
		e?.preventDefault();
		if (saving) return;
		saving = true;
		typing = false;
		const asked = asksPrivate;
		askNow();
		await answer;
		await tick();
		askWhere();
		await wonder;
		await tick();
		if (!check()) {
			saving = false;
			return reveal();
		}
		// Nobody has seen the box yet when only now it is known not to run here
		if (asksPrivate && !asked && !locked) {
			saving = false;
			await tick();
			return box?.focus();
		}
		const fallback = editing ? m.models_update_error() : m.models_create_error();
		const next = input();
		const same =
			!!editing && !next.api_key && !next.clear_api_key && connects(next) === connects(editing);
		try {
			if (!tried && !same) {
				problem = '';
				const result = await testModelInput(next, editing?.id ?? '', m.models_test_error());
				const served = result.server_context_tokens ?? 0;
				const small = !contextTokens && served > 0 && served < MIN_CONTEXT;
				if (!contextTokens && served >= MIN_CONTEXT) next.context_tokens = served;
				else if (result.ok) problem = result.warning ?? '';
				if (small && result.service) problem = raiseWindow(result.service, next.model, served);
				if (!result.ok) problem = result.message;
				if (problem) {
					tried = true;
					return;
				}
			}
			const saved = editing
				? await updateModel(editing.id, next, fallback)
				: await createModel(next, fallback);
			service.apiKey = '';
			dialog?.close();
			onSaved(saved, !editing);
		} catch (err) {
			if (err instanceof ModelApiError && err.field)
				errors = { ...errors, [err.field]: err.message[0].toUpperCase() + err.message.slice(1) };
			else problem = err instanceof Error ? err.message : fallback;
		} finally {
			saving = false;
			void reveal();
		}
	}

	function submitOnEnter(e: KeyboardEvent) {
		const typed = e.composedPath()[0];
		if (e.key !== 'Enter' || e.isComposing || !(typed instanceof HTMLInputElement)) return;
		if (typed.getAttribute('aria-expanded') !== 'false') return; // It is open, or no list at all
		void tick().then(() => save());
	}

	/** What changes the connection, so what was found wrong with it is no longer known. */
	function change(set: () => void) {
		set();
		problem = '';
		errors = {};
		tried = false;
	}
	const text = (set: (v: string) => void) => (e: CustomEvent<{ value: string }>) =>
		change(() => set(e.detail.value));

	function choose(e: CustomEvent<{ value: string }>) {
		change(() => take(chooseRunner(service, e.detail.value as Runner)));
		found = [];
		typing = false;
		askNow();
	}

	// Typed when the service gives no list. Until it has answered there is nothing to choose from
	let asksModel = $derived(
		!!service.runner && (!!editing || !!service.model || !!offered || unlisted || !!errors.model)
	);

	let automatic = $derived.by(() => {
		if (editing && !moved && !editing.location) return m.models_location_not_set();
		const where = runsAt(service.runner, suggestion);
		return where
			? m.models_automatic_location({ location: locationName(where) })
			: m.models_automatic();
	});

	let saveLabel = $derived(
		tried ? m.models_save_anyway() : editing ? m.models_save_button() : m.models_add_button()
	);
</script>

{#snippet addressField()}
	<mm-text-field
		label={m.models_base_url_label()}
		placeholder={service.runner === 'own'
			? suggested
			: service.runner === 'anthropic'
				? m.models_base_url_anthropic_placeholder()
				: m.models_base_url_other_placeholder()}
		mono
		value={service.baseURL}
		error={errors.base_url ?? (blamed === 'no_answer' ? m.models_error_no_answer() : '')}
		onmm-input={text((v) => {
			service.baseURL = v;
			typing = true;
			if (!service.apiKey.trim() && !editing?.has_api_key) askFor(600);
		})}
		onmm-change={() => {
			typing = false;
			askNow();
		}}
	></mm-text-field>
{/snippet}

{#snippet keyField()}
	<mm-text-field
		label={m.models_api_key_label()}
		type="password"
		optional={!hosted}
		placeholder={keyStored ? m.models_api_key_keep() : ''}
		value={service.apiKey}
		error={errors.api_key ??
			(blamed === 'key_refused'
				? service.apiKey.trim() || keyStored
					? m.models_error_key_refused()
					: m.models_error_key_needed()
				: '')}
		autocomplete="off"
		onmm-input={text((v) => {
			took = undefined;
			take(typeKey(service, v));
			typing = true;
			askFor(600);
		})}
		onmm-change={() => {
			typing = false;
			askNow();
		}}
	></mm-text-field>
{/snippet}

{#snippet privateBox(checked: boolean)}
	<div class="mm-stack" style="--mm-gap: var(--space-1)">
		<mm-checkbox
			bind:this={box}
			label={m.models_withhold_label()}
			description={m.models_withhold_help()}
			{checked}
			disabled={locked}
			onmm-change={(e: CustomEvent<{ checked: boolean }>) => {
				withhold = e.detail.checked;
				touched = true;
			}}
		></mm-checkbox>
		{#if locked || partly}
			<span class="mm-caption why">
				{#if locked}
					{allowed === 'local' ? m.models_withhold_local() : m.models_withhold_local_private()}
				{/if}
				{#if partly}{m.models_withhold_partly()}{/if}
			</span>
		{/if}
	</div>
{/snippet}

<mm-dialog
	bind:this={dialog}
	heading={editing ? m.models_edit_heading({ name: editing.name }) : m.models_add_heading()}
	size="md"
	onmm-close={() => {
		service.apiKey = '';
		opened = false;
		clearTimeout(timer);
		asking?.abort();
		looking?.abort();
	}}
>
	<form bind:this={form} class="mm-stack" style="--mm-gap: var(--space-5)" onsubmit={save}>
		{#each usable as f (f.base_url)}
			<mm-button class="found" icon="bolt" onclick={() => use(f)}>
				{f.here
					? own
						? m.models_use_here({ model: shownName(f.model) })
						: m.models_use_on_server({ model: shownName(f.model) })
					: m.models_use_from({ model: shownName(f.model), service: f.service })}
			</mm-button>
		{/each}
		{#if tooSmall}
			<mm-callout tone="info" compact>
				{raiseWindow(tooSmall.service, tooSmall.model, tooSmall.context_tokens ?? 0)}
			</mm-callout>
		{/if}
		<mm-radio-group
			class="runners"
			label={m.models_runner_label()}
			orientation="horizontal"
			value={service.runner}
			error={errors.runner ?? ''}
			onmm-change={choose}
		>
			{#each providers as p (p.id)}
				<mm-radio value={p.id}>{p.name}</mm-radio>
			{/each}
			<mm-radio value="own">{m.models_runner_own()}</mm-radio>
			<mm-radio value="other">{m.models_runner_other()}</mm-radio>
		</mm-radio-group>
		{#if service.runner && !hosted}{@render addressField()}{/if}
		{#if unheard}
			<span class="mm-caption">
				{onLocalhost(address)
					? m.models_container_localhost({ address: suggested })
					: m.models_container_ollama()}
				<a class="mm-link" href={CONTAINER_DOCS} target="_blank" rel="external noopener noreferrer">
					{m.models_container_ollama_link()}
				</a>
			</span>
		{/if}
		{@render keyField()}
		{#if asksModel}
			<!-- With its list closed Enter does what it does in every other field -->
			<div bind:this={modelField} onkeydowncapture={submitOnEnter} role="presentation">
				{#if offered?.models.length}
					<mm-combobox
						label={m.models_model_label()}
						allow-custom
						style="inline-size: 100%"
						value={service.model}
						error={errors.model ?? ''}
						onmm-change={text((v) => (service.model = v))}
					>
						{#each offered.models as o (o.id)}
							<mm-option value={o.id} label={o.id}></mm-option>
						{/each}
					</mm-combobox>
				{:else}
					<mm-text-field
						label={m.models_model_label()}
						mono
						value={service.model}
						error={errors.model ?? ''}
						onmm-input={text((v) => (service.model = v))}
					></mm-text-field>
				{/if}
			</div>
		{/if}
		{#if asksPrivate}{@render privateBox(withhold || locked)}{/if}
		{#if countsLocal}<span class="mm-caption">{m.models_counts_local()}</span>{/if}
		<mm-disclosure
			summary={m.models_more_settings()}
			open={more}
			onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (more = e.detail.open)}
		>
			<div class="mm-stack" style="--mm-gap: var(--space-5)">
				<mm-text-field
					label={m.common_name()}
					placeholder={service.model.trim()}
					value={name}
					error={errors.name ?? ''}
					onmm-input={(e: CustomEvent<{ value: string }>) => (name = e.detail.value)}
				></mm-text-field>
				{#if hosted}{@render addressField()}{/if}
				<div class="pair">
					<mm-select
						label={m.models_protocol_label()}
						value={service.format}
						error={errors.protocol ?? ''}
						style="inline-size: 100%"
						onmm-change={text((v) => (service.format = v as ModelProtocol | ''))}
					>
						{#if !editing && !hosted}
							<mm-option value="" label={m.models_automatic()}></mm-option>
						{/if}
						<mm-option value="openai" label={m.models_protocol_openai()}></mm-option>
						<mm-option value="anthropic" label={m.models_protocol_anthropic()}></mm-option>
					</mm-select>
					<mm-select
						label={m.models_effort_label()}
						value={efforts.includes(effort) ? effort : ''}
						error={errors.effort ?? ''}
						style="inline-size: 100%"
						onmm-change={text((v) => (effort = v))}
					>
						<mm-option value="" label={m.models_effort_default()}></mm-option>
						{#each efforts as level (level)}
							<mm-option value={level} label={effortLabel[level]()}></mm-option>
						{/each}
					</mm-select>
					<mm-number-field
						label={m.models_context_label()}
						unit={m.models_tokens_unit()}
						placeholder={m.models_automatic()}
						no-steppers
						value={contextTokens}
						error={errors.context_tokens ?? ''}
						onmm-input={text((v) => (contextTokens = v))}
					></mm-number-field>
					<mm-number-field
						label={m.models_max_output_label()}
						unit={m.models_tokens_unit()}
						placeholder={m.models_automatic()}
						min={0}
						no-steppers
						value={maxOutputTokens}
						error={errors.max_output_tokens ?? ''}
						onmm-input={text((v) => (maxOutputTokens = v))}
					></mm-number-field>
				</div>
				{#if service.runner}
					<mm-select
						label={m.models_location_label()}
						help={location === 'local' ? m.models_location_caution() : ''}
						error={errors.location ?? ''}
						value={corrected?.at === at
							? corrected.where
							: location === editing?.location
								? location
								: ''}
						style="inline-size: min(24rem, 100%)"
						onmm-change={text((v) => (corrected = { at, where: v as ModelLocation | '' }))}
					>
						<mm-option value="" label={automatic}></mm-option>
						{#each locations as l (l.value)}
							<mm-option value={l.value} label={l.label()} description={l.help()}></mm-option>
						{/each}
					</mm-select>
				{/if}
				{#if location === 'local' && !asksPrivate}{@render privateBox(keeps)}{/if}
				<div class="mm-stack" style="--mm-gap: var(--space-2)">
					<strong>{m.models_price_heading()}</strong>
					{#if known?.source === 'list'}
						<span class="mm-muted">{m.models_price_list_help()}</span>
					{/if}
					<div class="prices">
						<mm-number-field
							label={m.models_input_price_label()}
							min={0}
							no-steppers
							placeholder={known?.input_price_per_mtok?.toString() ?? ''}
							value={inputPrice}
							error={errors.input_price_per_mtok ?? ''}
							onmm-input={(e: CustomEvent<{ value: string }>) => (inputPrice = e.detail.value)}
						></mm-number-field>
						<mm-number-field
							label={m.models_output_price_label()}
							min={0}
							no-steppers
							placeholder={known?.output_price_per_mtok?.toString() ?? ''}
							value={outputPrice}
							error={errors.output_price_per_mtok ?? ''}
							onmm-input={(e: CustomEvent<{ value: string }>) => (outputPrice = e.detail.value)}
						></mm-number-field>
						<mm-number-field
							label={m.models_cached_price_label()}
							min={0}
							no-steppers
							placeholder={known?.cached_input_price_per_mtok?.toString() ?? ''}
							value={cachedPrice}
							error={errors.cached_input_price_per_mtok ?? ''}
							onmm-input={(e: CustomEvent<{ value: string }>) => (cachedPrice = e.detail.value)}
						></mm-number-field>
					</div>
				</div>
				{#if editing?.has_api_key}
					<mm-checkbox
						label={m.models_api_key_clear()}
						checked={removeKey}
						onmm-change={(e: CustomEvent<{ checked: boolean }>) => {
							removeKey = e.detail.checked;
							tried = false;
						}}
					></mm-checkbox>
				{/if}
			</div>
		</mm-disclosure>
		<div
			class="outcome"
			bind:this={outcome}
			role="group"
			tabindex="-1"
			aria-live="polite"
			onkeydown={(e) => {
				if (e.key !== 'Tab' || e.shiftKey) return;
				e.preventDefault();
				saveButton?.focus();
			}}
		>
			{#if problem}
				<mm-callout tone="danger" compact>{problem}</mm-callout>
			{/if}
		</div>
		<button type="submit" hidden aria-hidden="true" tabindex="-1"></button>
	</form>
	<mm-button slot="footer" data-close="cancel">{m.common_cancel()}</mm-button>
	<mm-button
		bind:this={saveButton}
		slot="footer"
		variant="primary"
		loading={saving}
		onclick={() => save()}
	>
		{saveLabel}
	</mm-button>
</mm-dialog>

<style>
	/* Room for the focus ring, which the dialog's edge would cut off */
	.found {
		margin-block-start: var(--space-1);
	}
	/* Names of model files are long */
	.found::part(button) {
		block-size: auto;
		padding-block: var(--space-2);
		white-space: normal;
		overflow-wrap: anywhere;
	}
	/* Lines up with the words of the box above it */
	.why {
		padding-inline-start: var(--space-6);
	}
	.outcome:focus {
		outline: none;
	}
	.outcome:not(:has(> *)) {
		display: none;
	}
	.pair {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
		gap: var(--space-4);
	}
	.prices {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(8rem, 1fr));
		gap: var(--space-4);
	}
</style>
