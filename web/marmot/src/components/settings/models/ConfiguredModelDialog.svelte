<script lang="ts">
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import { testModel, type ModelConnection, type ModelTestResult } from '#lib/models/api.ts';
	import { locationName } from '#lib/models/location.ts';
	import ModelTestOutcome from './ModelTestOutcome.svelte';

	// Shows every setting of a model that Marmot's configuration defines, in the order the edit dialog has them. Nothing here can be changed or saved.

	let { canManage, onTested }: { canManage: boolean; onTested: () => void } = $props();

	let dialog = $state<MmDialog>();
	let conn = $state<ModelConnection | null>(null);
	let testing = $state(false);
	let result = $state<ModelTestResult | null>(null);
	let error = $state('');

	export function open(c: ModelConnection) {
		conn = c;
		result = null;
		error = '';
		dialog?.show();
	}

	const effortLabel: Record<string, () => string> = {
		low: m.models_effort_low,
		medium: m.models_effort_medium,
		high: m.models_effort_high,
		xhigh: m.models_effort_xhigh,
		max: m.models_effort_max
	};

	const priceText = (price: number | undefined) =>
		price == null ? m.models_not_set() : m.models_price_value({ price: price.toString() });

	function keyText(c: ModelConnection): string {
		if (!c.has_api_key) return m.models_api_key_none();
		const name = c.api_key_source?.name ?? '';
		switch (c.api_key_source?.type) {
			case 'env':
				return m.models_api_key_from_env({ name });
			case 'file':
				return m.models_api_key_from_file({ name });
			case 'value':
				return m.models_api_key_from_value();
			default:
				return m.models_api_key_is_set();
		}
	}

	async function test() {
		if (!conn || testing) return;
		const tested = conn;
		testing = true;
		result = null;
		error = '';
		try {
			const outcome = await testModel(tested.id, m.models_test_error());
			if (conn === tested) result = outcome;
			onTested();
		} catch (err) {
			error = err instanceof Error ? err.message : m.models_test_error();
		} finally {
			testing = false;
		}
	}
</script>

<mm-dialog bind:this={dialog} heading={conn?.name ?? ''} size="md">
	{#if conn}
		<div class="mm-stack" style="--mm-gap: var(--space-5)">
			<mm-callout tone="info" compact>{m.models_config_dialog_note()}</mm-callout>
			<mm-description-list>
				<mm-description term={m.models_protocol_label()}>
					{conn.protocol === 'anthropic'
						? m.models_protocol_anthropic()
						: m.models_protocol_openai()}
				</mm-description>
				<mm-description term={m.models_base_url_label()} mono>
					{conn.base_url || m.models_base_url_anthropic_placeholder()}
				</mm-description>
				<mm-description term={m.models_model_label()} mono>{conn.model}</mm-description>
				<mm-description term={m.models_location_label()}>
					{locationName(conn.location) || m.models_location_not_set()}
				</mm-description>
				<mm-description term={m.models_context_label()}>
					{m.models_tokens({ count: conn.context_tokens.toLocaleString() })}
				</mm-description>
				<mm-description term={m.models_max_output_label()}>
					{conn.max_output_tokens ? conn.max_output_tokens.toLocaleString() : m.models_not_set()}
				</mm-description>
				<mm-description term={m.models_effort_label()}>
					{(effortLabel[conn.effort] ?? m.models_effort_default)()}
				</mm-description>
				<mm-description term={m.models_input_price_label()}>
					{priceText(conn.input_price_per_mtok)}
				</mm-description>
				<mm-description term={m.models_output_price_label()}>
					{priceText(conn.output_price_per_mtok)}
				</mm-description>
				<mm-description term={m.models_cached_price_label()}>
					{priceText(conn.cached_input_price_per_mtok)}
				</mm-description>
				<mm-description term={m.models_api_key_label()}>{keyText(conn)}</mm-description>
			</mm-description-list>
			{#if result}
				<ModelTestOutcome {result} />
			{/if}
			{#if error}
				<mm-callout tone="danger" compact>{error}</mm-callout>
			{/if}
		</div>
	{/if}
	<mm-button slot="footer" data-close="cancel">{m.common_close()}</mm-button>
	{#if canManage}
		<mm-button slot="footer" icon="play-arrow" loading={testing} onclick={test}>
			{m.models_test_button()}
		</mm-button>
	{/if}
</mm-dialog>
