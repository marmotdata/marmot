<script lang="ts">
	import type { MmDialog } from '@marmotdata/elements/dialog.js';
	import { m } from '#lib/paraglide/messages.js';
	import type { ModelConnection } from '#lib/models/api.ts';
	import { pricesOf } from '#lib/models/form.ts';
	import { locationName } from '#lib/models/location.ts';

	// Shows every setting of a model to someone who cannot change it: one from Marmot's configuration, or any for someone who may only look.

	let dialog = $state<MmDialog>();
	let conn = $state<ModelConnection | null>(null);

	export function open(c: ModelConnection) {
		conn = c;
		dialog?.show();
	}

	const effortLabel: Record<string, () => string> = {
		low: m.models_effort_low,
		medium: m.models_effort_medium,
		high: m.models_effort_high,
		xhigh: m.models_effort_xhigh,
		max: m.models_effort_max
	};

	let prices = $derived(conn ? pricesOf(conn) : null);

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

	const identityRows = (w: NonNullable<ModelConnection['workload_identity']>) =>
		[
			[m.models_federation_rule_label(), w.federation_rule_id],
			[m.models_organization_label(), w.organization_id],
			[m.models_service_account_label(), w.service_account_id],
			[m.models_workspace_label(), w.workspace_id],
			[m.models_identity_token_file_label(), w.identity_token_path]
		].filter(([, value]) => value);
</script>

<mm-dialog bind:this={dialog} heading={conn?.name ?? ''} size="md">
	{#if conn}
		<div class="mm-stack" style="--mm-gap: var(--space-5)">
			{#if conn.read_only}
				<mm-callout tone="info" compact>{m.models_config_dialog_note()}</mm-callout>
			{/if}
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
					{priceText(prices?.input)}
				</mm-description>
				<mm-description term={m.models_output_price_label()}>
					{priceText(prices?.output)}
				</mm-description>
				<mm-description term={m.models_cached_price_label()}>
					{priceText(prices?.cached)}
				</mm-description>
				{#if conn.workload_identity}
					<mm-description term={m.models_sign_in_label()}>
						{m.models_sign_in_workload_identity()}
					</mm-description>
					{#each identityRows(conn.workload_identity) as [term, value] (term)}
						<mm-description {term} mono>{value}</mm-description>
					{/each}
				{:else}
					<mm-description term={m.models_api_key_label()}>{keyText(conn)}</mm-description>
				{/if}
			</mm-description-list>
			{#if conn.last_test_ok === false && conn.last_test_message}
				<mm-callout tone="danger" compact>{conn.last_test_message}</mm-callout>
			{/if}
		</div>
	{/if}
	<mm-button slot="footer" data-close="cancel">{m.common_close()}</mm-button>
</mm-dialog>
