<script lang="ts">
	import '@marmotdata/elements/combobox.js';
	import { tick, untrack } from 'svelte';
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
		type SensitiveData
	} from '#lib/models/api.ts';
	import {
		addressOf,
		defaultPrices,
		inferProtocol,
		nameFor,
		shownName,
		onLocalhost,
		onThisMachine,
		startingContext,
		withScheme
	} from '#lib/models/form.ts';
	import { permits } from '#lib/models/sensitive.ts';
	import { locationHelp, locations } from '#lib/models/location.ts';

	// Adds a model or edits one. It asks for what only the person knows and works out the rest, which the fold shows for the few who want to set it. A stored API key is never sent to the browser: typing a new one replaces it.

	let {
		models,
		allowed,
		asksLocation,
		onSaved
	}: {
		models: ModelConnection[];
		/** Where sensitive data may go, once known. */
		allowed: SensitiveData['allowed'] | undefined;
		/** Whether anything goes by where a model runs. */
		asksLocation: boolean;
		onSaved: (saved: ModelConnection, added: boolean) => void;
	} = $props();

	const MIN_CONTEXT = 32768;

	let dialog = $state<MmDialog>();
	let editing = $state<ModelConnection | null>(null);
	let name = $state('');
	let format = $state<ModelProtocol | ''>('');
	let baseURL = $state('');
	let model = $state('');
	let contextTokens = $state('');
	let maxOutputTokens = $state('');
	let effort = $state('');
	let inputPrice = $state('');
	let outputPrice = $state('');
	let cachedPrice = $state('');
	let location = $state<ModelLocation | ''>('');
	let suggestion = $state<LocationSuggestion | null>(null);
	// Until a suggestion is there nothing is asked, since one question would turn into the other under someone's pointer
	let guessing = $state(false);
	let apiKey = $state('');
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

	let protocol = $derived(format || inferProtocol(baseURL, model, apiKey));

	// What the service at the address says it has, so nobody has to know a model's exact name
	let offered = $state<OfferedModels | null>(null);
	// The model filled in from it, which another answer may replace. One that was typed or picked stays
	let guessed = $state('');
	let asking: AbortController | null = null;
	let asked = '';
	let answer: Promise<void> = Promise.resolve();
	let timer: ReturnType<typeof setTimeout>;
	let modelField = $state<HTMLElement>();

	// The address filled in for the key, which goes when the key does
	let addressed = '';
	function belongs() {
		if (editing || (baseURL && baseURL !== addressed)) return;
		const next = addressOf(apiKey);
		// The next service has other models
		if (next !== addressed && offered?.models.some((o) => o.id === model)) model = '';
		baseURL = addressed = next;
	}

	const service = () => ({
		protocol,
		base_url: withScheme(baseURL),
		api_key: apiKey.trim() || undefined,
		id: editing?.id
	});

	/** Asks which models the service has. A half-typed address never gets the key: with one in the form, the address is asked only once it is left. */
	function askFor(delay: number) {
		clearTimeout(timer);
		timer = setTimeout(askNow, delay);
	}

	function askNow() {
		clearTimeout(timer);
		const to = service();
		if (!opened || JSON.stringify(to) === asked) return;
		asking?.abort();
		asked = JSON.stringify(to);
		offered = null;
		if (!to.base_url && (to.protocol !== 'anthropic' || (!to.api_key && !editing))) return;
		const stop = (asking = new AbortController());
		answer = offeredModels(to, stop.signal)
			.then((found) => {
				if (stop.signal.aborted) return;
				// The field changes into a list, which would take the cursor from someone typing in it
				const here = !!modelField?.contains(document.activeElement);
				offered = here && model.trim() ? { ...found, models: [] } : found;
				if (!model.trim() || model === guessed) {
					model = guessed = found.suggested ?? '';
					// Yes was said of the address before this model was known
					if (vouched && /cloud/i.test(model)) {
						location = '';
						vouched = false;
					}
				}
				if (here && offered.models.length)
					void tick().then(() => modelField?.querySelector('mm-combobox')?.focus());
			})
			.catch(() => {}); // Then the name is typed, and saving says what is wrong with the address or the key
	}

	// A model that already runs on Marmot's machine, so the first one needs no typing. It waits for someone to press it, which is also their word on where it runs
	let found = $state<FoundModel[]>([]);
	let usable = $derived(found.filter((f) => !f.too_small));
	let tooSmall = $derived(usable.length ? undefined : found.find((f) => f.too_small));
	// The word given was for that model at that address, so it goes when either is changed
	let vouched = false;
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
				if (!baseURL && !apiKey && !model) found = f.models;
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
		unplace();
		baseURL = f.base_url;
		model = f.model;
		// A key typed for another service is not for this one
		apiKey = format = contextTokens = '';
		errors = {};
		problem = '';
		tried = typing = false;
		found = [];
		if (!f.here) return askNow();
		place('local');
		vouched = true;
		await save();
	}

	// Said once the field is left, not to someone still typing
	let typing = $state(false);
	let blamed = $derived(typing ? undefined : offered?.problem);
	let unheard = $derived(contained && blamed === 'no_answer' && onThisMachine(baseURL));

	let servedContext = $derived(
		offered?.models.find((o) => o.id === model.trim())?.context_tokens ?? 0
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

	let edited = $derived(
		!!editing && (editing.base_url !== baseURL.trim() || editing.model !== model.trim())
	);
	// Anthropic's own API is what an empty address means there; the other protocol needs one
	let address = $derived(
		opened && (baseURL.trim() || (protocol === 'anthropic' && model.trim()))
			? JSON.stringify({ base_url: withScheme(baseURL), model: model.trim() })
			: ''
	);
	let guessedAt = '';
	// A suggestion is only a help, so without one the form says what it says of any address
	$effect(() => {
		const asked = address;
		// A model filled in for the same address changes the suggestion at most, so the question stays where it is
		const at = asked && JSON.parse(asked).base_url;
		if (!asked || at !== guessedAt) suggestion = null;
		guessedAt = at;
		guessing = !!asked && !untrack(() => suggestion);
		if (!asked) return;
		const stop = new AbortController();
		const wait = setTimeout(async () => {
			try {
				const found = await suggestLocation(JSON.parse(asked), stop.signal, '');
				if (!stop.signal.aborted) suggestion = found;
			} catch {
				// See above
			}
			if (!stop.signal.aborted) guessing = false;
		}, 300);
		return () => {
			clearTimeout(wait);
			stop.abort();
		};
	});
	// Nobody should first meet the rule in a run it stopped
	let blocked = $derived(
		!!allowed &&
			(!!location || !!address) &&
			!permits(allowed, location) &&
			!models.some((c) => c.id !== editing?.id && permits(allowed, c.location))
	);

	// Set when a local-looking model was said to run somewhere else
	let elsewhere = $state(false);
	// Said and asked in one sentence, so what follows from the answer is not said again
	let asksContract = $derived(
		blocked &&
			allowed === 'local_private' &&
			!location &&
			!elsewhere &&
			suggestion?.location_suggested === 'external'
	);
	let told = $state(false);
	function contract(yes: boolean) {
		told = true;
		return said(yes ? 'private' : 'external');
	}
	// The address the location was given for, since what holds for one provider says nothing of the next
	let placedAt: string | null = null;
	function place(where: ModelLocation | '') {
		location = where;
		placedAt = withScheme(baseURL);
		vouched = false;
	}
	function unplace() {
		location = '';
		placedAt = null;
		vouched = elsewhere = told = false;
	}

	/** Takes the answer to where a model runs. The choice takes the buttons' place, and so the focus. */
	async function said(where: ModelLocation | '') {
		place(where);
		vouched = where === 'local';
		elsewhere = !where;
		await tick();
		form?.querySelector<HTMLElement>('mm-segmented-control')?.focus();
	}

	let known = $derived(defaultPrices(location, suggestion));
	let help = $derived(locationHelp(location, elsewhere ? null : suggestion, edited));
	// In a container nothing on this machine is at localhost, so where it runs is not the question yet
	let asksWhere = $derived(
		!!location || (asksLocation && !!address && !guessing && !(unheard && onLocalhost(baseURL)))
	);

	/** Opens the dialog empty to add a model, or filled in from conn to edit it, with what was wrong at its last test. A model picked elsewhere from those found is used as if pressed here. */
	export function open(conn: ModelConnection | null, picked?: FoundModel) {
		const number = (n: number | undefined) => (n == null ? '' : String(n));
		editing = conn;
		name = conn?.name ?? '';
		format = conn?.protocol ?? '';
		baseURL = conn?.base_url ?? '';
		model = conn?.model ?? '';
		contextTokens = number(conn?.context_tokens);
		maxOutputTokens = number(conn?.max_output_tokens || undefined);
		effort = conn?.effort ?? '';
		inputPrice = number(conn?.input_price_per_mtok);
		outputPrice = number(conn?.output_price_per_mtok);
		cachedPrice = number(conn?.cached_input_price_per_mtok);
		location = conn?.location ?? '';
		vouched = elsewhere = told = false;
		placedAt = conn?.location ? conn.base_url : null;
		more = false;
		apiKey = '';
		removeKey = false;
		errors = {};
		problem = conn?.last_test_ok === false ? (conn.last_test_message ?? '') : '';
		tried = false;
		offered = null;
		guessed = asked = addressed = '';
		typing = false;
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
			name: name.trim() || nameFor(model, others),
			protocol,
			base_url:
				offered?.models.length && withScheme(baseURL) !== editing?.base_url
					? offered.base_url
					: withScheme(baseURL),
			model: model.trim(),
			context_tokens: Number(contextTokens) || startingContext(servedContext) || MIN_CONTEXT,
			max_output_tokens: Number(maxOutputTokens) || 0,
			effort: efforts.includes(effort) ? effort : '',
			input_price_per_mtok: price(inputPrice),
			output_price_per_mtok: price(outputPrice),
			cached_input_price_per_mtok: price(cachedPrice),
			location: location || undefined
		};
		if (apiKey.trim()) out.api_key = apiKey.trim();
		else if (removeKey) out.clear_api_key = true;
		return out;
	}

	function check(): boolean {
		const next: Record<string, string> = {};
		if (protocol === 'openai' && !baseURL.trim())
			next.base_url = apiKey.trim() ? m.models_error_base_url_for_key() : m.models_error_base_url();
		// With the address or a key the model may fill itself in
		if (!model.trim() && !offered?.problem && !next.base_url) next.model = m.models_error_model();
		else if (!contextTokens && servedContext && servedContext < MIN_CONTEXT)
			next.model = m.models_error_context_small({ min: MIN_CONTEXT });
		if (contextTokens && Number(contextTokens) < MIN_CONTEXT)
			next.context_tokens = m.models_error_context_small({ min: MIN_CONTEXT });
		if (!!inputPrice.trim() !== !!outputPrice.trim() || (cachedPrice.trim() && !inputPrice.trim()))
			next[inputPrice.trim() ? 'output_price_per_mtok' : 'input_price_per_mtok'] =
				m.models_error_both_prices();
		errors = next;
		return Object.keys(next).length === 0 && !!model.trim();
	}

	const SHOWN = ['base_url', 'model', 'api_key', 'location'];

	/** Brings what was found into view, since the form can be longer than the window. */
	async function reveal() {
		if (Object.keys(errors).some((f) => !SHOWN.includes(f))) more = true;
		await tick();
		if (problem && opened) return outcome?.focus();
		const wrong = [
			...(form?.querySelectorAll<HTMLElement & { error?: string }>(
				'mm-text-field, mm-combobox, mm-number-field, mm-select'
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
		askNow();
		await answer;
		if (!check()) {
			saving = false;
			return reveal();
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
			apiKey = '';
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

	const text = (set: (v: string) => void) => (e: CustomEvent<{ value: string }>) => {
		const before = baseURL + ' ' + model;
		set(e.detail.value);
		if (before !== baseURL + ' ' + model) {
			if (vouched) location = '';
			vouched = elsewhere = false;
		}
		if (placedAt !== null && placedAt !== withScheme(baseURL)) unplace();
		problem = '';
		errors = {};
		tried = false;
	};

	let saveLabel = $derived(
		tried ? m.models_save_anyway() : editing ? m.models_save_button() : m.models_add_button()
	);
</script>

<mm-dialog
	bind:this={dialog}
	heading={editing ? m.models_edit_heading({ name: editing.name }) : m.models_add_heading()}
	size="md"
	onmm-close={() => {
		apiKey = '';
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
		<mm-text-field
			label={m.models_api_key_label()}
			type="password"
			optional
			placeholder={editing?.has_api_key ? m.models_api_key_keep() : ''}
			value={apiKey}
			error={errors.api_key ??
				(blamed === 'key_refused'
					? apiKey.trim() || editing?.has_api_key
						? m.models_error_key_refused()
						: m.models_error_key_needed()
					: '')}
			autocomplete="off"
			onmm-input={text((v) => {
				apiKey = v;
				belongs();
				typing = true;
				askFor(600);
			})}
			onmm-change={() => {
				typing = false;
				askNow();
			}}
		></mm-text-field>
		<mm-text-field
			label={editing ? m.models_base_url_label() : m.models_base_url_unless_claude()}
			placeholder={suggested}
			mono
			value={baseURL}
			error={errors.base_url ?? (blamed === 'no_answer' ? m.models_error_no_answer() : '')}
			onmm-input={text((v) => {
				baseURL = v;
				typing = true;
				if (!apiKey.trim() && !editing?.has_api_key) askFor(600);
			})}
			onmm-change={() => {
				typing = false;
				askNow();
			}}
		></mm-text-field>
		{#if unheard}
			<span class="mm-caption">
				{onLocalhost(baseURL)
					? m.models_container_localhost({ address: suggested })
					: m.models_container_ollama()}
				<a class="mm-link" href={CONTAINER_DOCS} target="_blank" rel="external noopener noreferrer">
					{m.models_container_ollama_link()}
				</a>
			</span>
		{/if}
		<!-- With its list closed Enter does what it does in every other field -->
		<div bind:this={modelField} onkeydowncapture={submitOnEnter} role="presentation">
			{#if offered?.models.length}
				<mm-combobox
					label={m.models_model_label()}
					allow-custom
					style="inline-size: 100%"
					value={model}
					error={errors.model ?? ''}
					onmm-change={text((v) => (model = v))}
				>
					{#each offered.models as o (o.id)}
						<mm-option value={o.id} label={o.id}></mm-option>
					{/each}
				</mm-combobox>
			{:else}
				<mm-text-field
					label={m.models_model_label()}
					placeholder={m.models_model_placeholder()}
					mono
					value={model}
					error={errors.model ?? ''}
					onmm-input={text((v) => (model = v))}
				></mm-text-field>
			{/if}
		</div>
		{#if asksWhere}
			<div class="mm-stack" style="--mm-gap: var(--space-2)">
				{#if !location && !elsewhere && suggestion?.location_suggested === 'local'}
					<span>{help}</span>
					<div class="mm-row" style="--mm-gap: var(--space-2)">
						<mm-button onclick={() => said('local')}>
							{m.models_location_yes_local()}
						</mm-button>
						<mm-button variant="ghost" onclick={() => said('')}>
							{m.models_location_elsewhere()}
						</mm-button>
					</div>
				{:else if asksContract}
					<span>{m.models_location_contract()}</span>
					<div class="mm-row" style="--mm-gap: var(--space-2)">
						<mm-button onclick={() => contract(true)}>
							{m.models_location_contract_yes()}
						</mm-button>
						<mm-button onclick={() => contract(false)}>
							{m.models_location_contract_no()}
						</mm-button>
					</div>
				{:else}
					<mm-segmented-control
						label={m.models_location_label()}
						value={location}
						onmm-change={(e: CustomEvent<{ value: string }>) =>
							place(e.detail.value as ModelLocation)}
					>
						{#each locations as l (l.value)}
							<mm-segment value={l.value}>{l.label()}</mm-segment>
						{/each}
					</mm-segmented-control>
					{#if help}<span class="mm-caption">{help}</span>{/if}
				{/if}
				{#if errors.location}
					<mm-callout tone="danger" compact>{errors.location}</mm-callout>
				{/if}
			</div>
		{/if}
		{#if blocked && asksWhere && !asksContract && !told}
			<mm-callout tone="warning" compact>
				{location ? m.models_location_blocked() : m.models_location_until()}
			</mm-callout>
		{/if}
		<mm-disclosure
			summary={m.models_more_settings()}
			open={more}
			onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (more = e.detail.open)}
		>
			<div class="mm-stack" style="--mm-gap: var(--space-5)">
				<mm-text-field
					label={m.common_name()}
					placeholder={model.trim()}
					value={name}
					error={errors.name ?? ''}
					onmm-input={(e: CustomEvent<{ value: string }>) => (name = e.detail.value)}
				></mm-text-field>
				<div class="pair">
					<mm-select
						label={m.models_protocol_label()}
						value={format}
						error={errors.protocol ?? ''}
						style="inline-size: 100%"
						onmm-change={text((v) => (format = v as ModelProtocol | ''))}
					>
						{#if !editing}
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
