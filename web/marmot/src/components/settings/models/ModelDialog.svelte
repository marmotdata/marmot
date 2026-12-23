<script lang="ts">
	import { tick } from 'svelte';
	import '@marmotdata/elements/number-field.js';
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import {
		createModel,
		updateModel,
		suggestLocation,
		testModelInput,
		ModelApiError,
		type ModelConnection,
		type ModelConnectionInput,
		type LocationSuggestion,
		type ModelLocation,
		type ModelProtocol,
		type ModelTestResult,
		type SensitiveData
	} from '#lib/models/api.ts';
	import { permits } from '#lib/models/sensitive.ts';
	import { locationHelp, locations } from '#lib/models/location.ts';
	import ModelTestOutcome from './ModelTestOutcome.svelte';

	// Adds a model connection or edits one. The stored API key is never sent to the browser, so an edit offers to keep, replace or clear it rather than showing it.

	let {
		models,
		allowed,
		onSaved
	}: {
		models: ModelConnection[];
		/** Where sensitive data may go, once known. */
		allowed: SensitiveData['allowed'] | undefined;
		onSaved: (saved: ModelConnection) => void;
	} = $props();

	const MIN_CONTEXT = 32768;

	let dialog = $state<MmDialog>();
	let editing = $state<ModelConnection | null>(null);

	let name = $state('');
	let protocol = $state<ModelProtocol>('openai');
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
	let more = $state(false);
	let opened = $state(false);
	let apiKey = $state('');
	let keyAction = $state<'keep' | 'replace' | 'clear'>('keep');

	let errors = $state<Record<string, string>>({});
	let formError = $state('');
	let saving = $state(false);
	let testing = $state(false);
	let result = $state<ModelTestResult | null>(null);
	let form = $state<HTMLFormElement>();
	let outcome = $state<HTMLElement>();

	let hasStoredKey = $derived(!!editing?.has_api_key);
	let showKeyField = $derived(!hasStoredKey || keyAction === 'replace');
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
		opened && (baseURL.trim() || protocol === 'anthropic')
			? JSON.stringify({ base_url: baseURL.trim(), model: model.trim() })
			: ''
	);
	// A suggestion is only a help, so without one the form says what it says of any address
	$effect(() => {
		const asked = address;
		suggestion = null;
		if (!asked) return;
		const stop = new AbortController();
		const wait = setTimeout(async () => {
			try {
				const found = await suggestLocation(JSON.parse(asked), stop.signal, '');
				if (!stop.signal.aborted) suggestion = found;
			} catch {
				// See above
			}
		}, 300);
		return () => {
			clearTimeout(wait);
			stop.abort();
		};
	});
	// Nobody should first meet the rule in a run it stopped
	let blocked = $derived(
		!!allowed &&
			(!!location || !!suggestion) &&
			!permits(allowed, location) &&
			!models.some((c) => c.id !== editing?.id && permits(allowed, c.location))
	);

	/** Opens the dialog empty to add a model, or filled in from conn to edit it. */
	export function open(conn: ModelConnection | null) {
		editing = conn;
		name = conn?.name ?? '';
		protocol = conn?.protocol ?? 'openai';
		baseURL = conn?.base_url ?? '';
		model = conn?.model ?? '';
		contextTokens = conn ? String(conn.context_tokens) : String(MIN_CONTEXT);
		maxOutputTokens = conn?.max_output_tokens ? String(conn.max_output_tokens) : '';
		effort = conn?.effort ?? '';
		inputPrice = conn?.input_price_per_mtok != null ? String(conn.input_price_per_mtok) : '';
		outputPrice = conn?.output_price_per_mtok != null ? String(conn.output_price_per_mtok) : '';
		cachedPrice =
			conn?.cached_input_price_per_mtok != null ? String(conn.cached_input_price_per_mtok) : '';
		location = conn?.location ?? '';
		more = false;
		apiKey = '';
		keyAction = 'keep';
		errors = {};
		formError = '';
		result = null;
		opened = true;
		dialog?.show();
	}

	function price(value: string): number | undefined {
		const v = value.trim();
		return v === '' ? undefined : Number(v);
	}

	function input(): ModelConnectionInput {
		const out: ModelConnectionInput = {
			name: name.trim(),
			protocol,
			base_url: baseURL.trim(),
			model: model.trim(),
			context_tokens: Number(contextTokens) || 0,
			max_output_tokens: Number(maxOutputTokens) || 0,
			effort: efforts.includes(effort) ? effort : '',
			input_price_per_mtok: price(inputPrice),
			output_price_per_mtok: price(outputPrice),
			cached_input_price_per_mtok: price(cachedPrice),
			location: location || undefined
		};
		if (showKeyField && apiKey.trim()) out.api_key = apiKey.trim();
		if (hasStoredKey && keyAction === 'clear') out.clear_api_key = true;
		return out;
	}

	function check(): boolean {
		const next: Record<string, string> = {};
		if (!name.trim()) next.name = m.models_error_name();
		if (protocol === 'openai' && !baseURL.trim()) next.base_url = m.models_error_base_url();
		if (!model.trim()) next.model = m.models_error_model();
		const ctx = Number(contextTokens);
		if (!ctx) next.context_tokens = m.models_error_context();
		else if (ctx < MIN_CONTEXT)
			next.context_tokens = m.models_error_context_small({ min: MIN_CONTEXT });
		if (hasStoredKey && keyAction === 'replace' && !apiKey.trim())
			next.api_key = m.models_error_key_replace();
		errors = next;
		return Object.keys(next).length === 0;
	}

	function showError(err: unknown, fallback: string) {
		if (err instanceof ModelApiError && err.field) {
			errors = { ...errors, [err.field]: err.message };
			formError = '';
		} else {
			formError = err instanceof Error ? err.message : fallback;
		}
	}

	const FOLDED = [
		'max_output_tokens',
		'effort',
		'input_price_per_mtok',
		'output_price_per_mtok',
		'cached_input_price_per_mtok'
	];

	/** Brings what was found into view: the form is longer than most windows, and the buttons are under it. */
	async function reveal() {
		if (FOLDED.some((f) => errors[f])) more = true;
		await tick();
		const at = outcome?.childElementCount
			? outcome
			: form?.querySelector(
					':is(mm-text-field, mm-number-field, mm-select)[error]:not([error=""])'
				);
		at?.scrollIntoView({ block: 'nearest' });
	}

	async function test() {
		if (testing) return;
		if (!check()) return reveal();
		testing = true;
		result = null;
		formError = '';
		try {
			result = await testModelInput(input(), editing?.id ?? '', m.models_test_error());
		} catch (err) {
			showError(err, m.models_test_error());
		} finally {
			testing = false;
			void reveal();
		}
	}

	async function save(e?: Event) {
		e?.preventDefault();
		if (saving) return;
		if (!check()) return reveal();
		saving = true;
		formError = '';
		const fallback = editing ? m.models_update_error() : m.models_create_error();
		try {
			const saved = editing
				? await updateModel(editing.id, input(), fallback)
				: await createModel(input(), fallback);
			apiKey = '';
			dialog?.close();
			onSaved(saved);
		} catch (err) {
			showError(err, fallback);
			void reveal();
		} finally {
			saving = false;
		}
	}

	const text = (set: (v: string) => void) => (e: CustomEvent<{ value: string }>) => {
		set(e.detail.value);
		result = null;
	};
</script>

<mm-dialog
	bind:this={dialog}
	heading={editing ? m.models_edit_heading({ name: editing.name }) : m.models_add_heading()}
	size="md"
	onmm-close={() => {
		apiKey = '';
		opened = false;
	}}
>
	<form bind:this={form} class="mm-stack" style="--mm-gap: var(--space-5)" onsubmit={save}>
		<mm-text-field
			label={m.common_name()}
			help={m.models_name_help()}
			required
			value={name}
			error={errors.name ?? ''}
			onmm-input={text((v) => (name = v))}
		></mm-text-field>
		<mm-segmented-control
			label={m.models_protocol_label()}
			help={protocol === 'openai'
				? m.models_protocol_openai_help()
				: m.models_protocol_anthropic_help()}
			value={protocol}
			onmm-change={(e: CustomEvent<{ value: string }>) => {
				protocol = e.detail.value as ModelProtocol;
				result = null;
			}}
		>
			<mm-segment value="openai">{m.models_protocol_openai()}</mm-segment>
			<mm-segment value="anthropic">{m.models_protocol_anthropic()}</mm-segment>
		</mm-segmented-control>
		<mm-text-field
			type="url"
			label={m.models_base_url_label()}
			help={protocol === 'openai' ? m.models_base_url_help() : m.models_base_url_anthropic_help()}
			placeholder={protocol === 'openai'
				? m.models_base_url_placeholder()
				: m.models_base_url_anthropic_placeholder()}
			mono
			required={protocol === 'openai'}
			optional={protocol === 'anthropic'}
			value={baseURL}
			error={errors.base_url ?? ''}
			onmm-input={text((v) => (baseURL = v))}
		></mm-text-field>
		<mm-text-field
			label={m.models_model_label()}
			help={protocol === 'openai' ? m.models_model_help() : m.models_model_anthropic_help()}
			mono
			required
			autocomplete="off"
			value={model}
			error={errors.model ?? ''}
			onmm-input={text((v) => (model = v))}
		></mm-text-field>
		<mm-number-field
			label={m.models_context_label()}
			help={m.models_context_help({ min: MIN_CONTEXT })}
			required
			min={MIN_CONTEXT}
			no-steppers
			value={contextTokens}
			error={errors.context_tokens ?? ''}
			onmm-input={text((v) => (contextTokens = v))}
		></mm-number-field>
		{#if hasStoredKey}
			<mm-select
				label={m.models_api_key_label()}
				help={m.models_api_key_stored()}
				value={keyAction}
				onmm-change={(e: CustomEvent<{ value: string }>) => {
					keyAction = e.detail.value as typeof keyAction;
					apiKey = '';
					result = null;
				}}
			>
				<mm-option value="keep" label={m.models_api_key_keep()}></mm-option>
				<mm-option value="replace" label={m.models_api_key_replace()}></mm-option>
				<mm-option value="clear" label={m.models_api_key_clear()}></mm-option>
			</mm-select>
		{/if}
		{#if showKeyField}
			<mm-text-field
				type="password"
				label={hasStoredKey ? m.models_api_key_new_label() : m.models_api_key_label()}
				help={m.models_api_key_help()}
				optional={!hasStoredKey}
				required={hasStoredKey}
				autocomplete="new-password"
				value={apiKey}
				error={errors.api_key ?? ''}
				onmm-input={text((v) => (apiKey = v))}
			></mm-text-field>
		{:else if errors.api_key}
			<mm-callout tone="danger" compact>{errors.api_key}</mm-callout>
		{/if}
		<mm-select
			label={m.models_location_label()}
			help={locationHelp(location, suggestion, edited)}
			value={location}
			error={errors.location ?? ''}
			style="inline-size: 100%"
			onmm-change={(e: CustomEvent<{ value: string }>) =>
				(location = e.detail.value as ModelLocation | '')}
		>
			<mm-option value="" label={m.models_location_not_set()}></mm-option>
			{#each locations as l (l.value)}
				<mm-option value={l.value} label={l.label()} description={l.help()}></mm-option>
			{/each}
		</mm-select>
		{#if blocked}
			<mm-callout tone="warning" compact>{m.models_location_blocked()}</mm-callout>
		{/if}
		<mm-disclosure
			summary={m.models_more_settings()}
			open={more}
			onmm-toggle={(e: CustomEvent<{ open: boolean }>) => (more = e.detail.open)}
		>
			<div class="mm-stack" style="--mm-gap: var(--space-5)">
				<mm-number-field
					label={m.models_max_output_label()}
					help={m.models_max_output_help()}
					optional
					min={0}
					no-steppers
					value={maxOutputTokens}
					error={errors.max_output_tokens ?? ''}
					onmm-input={text((v) => (maxOutputTokens = v))}
				></mm-number-field>
				<mm-select
					label={m.models_effort_label()}
					help={m.models_effort_help()}
					value={efforts.includes(effort) ? effort : ''}
					error={errors.effort ?? ''}
					onmm-change={text((v) => (effort = v))}
				>
					<mm-option value="" label={m.models_effort_default()}></mm-option>
					{#each efforts as level (level)}
						<mm-option value={level} label={effortLabel[level]()}></mm-option>
					{/each}
				</mm-select>
				<div class="pair">
					<mm-number-field
						label={m.models_input_price_label()}
						help={m.models_price_help()}
						optional
						min={0}
						no-steppers
						value={inputPrice}
						error={errors.input_price_per_mtok ?? ''}
						onmm-input={text((v) => (inputPrice = v))}
					></mm-number-field>
					<mm-number-field
						label={m.models_output_price_label()}
						help={m.models_price_help()}
						optional
						min={0}
						no-steppers
						value={outputPrice}
						error={errors.output_price_per_mtok ?? ''}
						onmm-input={text((v) => (outputPrice = v))}
					></mm-number-field>
					<mm-number-field
						label={m.models_cached_price_label()}
						help={m.models_cached_price_help()}
						optional
						min={0}
						no-steppers
						value={cachedPrice}
						error={errors.cached_input_price_per_mtok ?? ''}
						onmm-input={text((v) => (cachedPrice = v))}
					></mm-number-field>
				</div>
			</div>
		</mm-disclosure>
		<div class="outcome" bind:this={outcome}>
			{#if result}
				<ModelTestOutcome {result} />
			{/if}
			{#if formError}
				<mm-callout tone="danger" compact>{formError}</mm-callout>
			{/if}
		</div>
	</form>
	<mm-button slot="footer" data-close="cancel" disabled={saving}>{m.common_cancel()}</mm-button>
	<mm-button slot="footer" icon="play-arrow" loading={testing} disabled={saving} onclick={test}>
		{m.models_test_button()}
	</mm-button>
	<mm-button slot="footer" variant="primary" loading={saving} onclick={save}>
		{editing ? m.models_save_button() : m.models_add_button()}
	</mm-button>
</mm-dialog>

<style>
	.outcome {
		display: grid;
		scroll-margin-block: var(--space-4);
		gap: var(--space-3);
	}
	.outcome:not(:has(> *)) {
		display: none;
	}
	.pair {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
		gap: var(--space-4);
	}
</style>
