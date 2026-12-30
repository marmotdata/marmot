<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import { formatNumber } from '#lib/utils/format.ts';
	import { formatDate } from '#lib/utils/format.ts';
	import {
		fieldNamedIn,
		type ConfigField,
		type ConnectionTestResult,
		type LessSafeSetting
	} from './pipeline';

	// What the last connection test found: what the plugin can see, what to settle although it connected, why it could not connect, or that it ran out of time
	let {
		result,
		error = '',
		counts = true,
		spec,
		ongoto,
		certificateField,
		testing = false,
		checking = false,
		creates = false,
		found = $bindable(),
		ontrust,
		onlesssafe,
		provider = '',
		onsteps
	}: {
		result: ConnectionTestResult | null;
		error?: string;
		/** Whether the numbers found hold for the filters as they are now. */
		counts?: boolean;
		spec?: ConfigField[] | null;
		/** Takes the person to a setting a warning names. */
		ongoto?: (path: string) => void;
		/** The setting that trusts a certificate, for a plugin that has one. */
		certificateField?: ConfigField;
		testing?: boolean;
		/** Whether a button here started the look before a pipeline is created, which is said beside it. */
		checking?: boolean;
		/** Whether the pipeline can be created from here: after a failed test all the same, and by giving up some protection once its test passes. */
		creates?: boolean;
		/** Where the answer stands, for the page to bring it into view as a test ends. */
		found?: HTMLElement;
		/** Trusts the certificate with this fingerprint and tests again. */
		ontrust?: (fingerprint: string) => void;
		/** Changes the setting that gives up some protection and tests again. */
		onlesssafe?: (change: LessSafeSetting) => void;
		/** The plugin's name, as the source is called here. */
		provider?: string;
		/** Shows the steps to have the source trust Marmot. */
		onsteps?: () => void;
	} = $props();

	let certificate = $derived(certificateField ? result?.certificate : undefined);
	let product = $derived(certificate?.product || m.pipelines_certificate_server());
	let where = $derived(certificate?.where || m.pipelines_certificate_where());
</script>

{#snippet status()}
	<span slot="actions" class="mm-caption" style="align-self: center" role="status">
		{checking ? m.pipelines_checking_connection() : ''}
	</span>
{/snippet}

{#if error || result}
	<div class="found" bind:this={found}>
		{#if error}
			<mm-callout tone="danger" compact heading={error}></mm-callout>
		{:else if result?.succeeded}
			<mm-callout tone="success" heading={m.pipelines_test_ok()}>
				{#if counts}
					<mm-description-list layout="inline-grid" columns={2}>
						<mm-description term={m.pipelines_tables_visible()}>
							{formatNumber(result.tables)}
						</mm-description>
						<mm-description term={m.pipelines_assets_visible()}>
							{formatNumber(result.assets)}
						</mm-description>
					</mm-description-list>
				{/if}
			</mm-callout>
			{#each result.warnings ?? [] as warning (warning)}
				{@const field = ongoto && fieldNamedIn(warning, spec)}
				<mm-callout tone="warning">
					{warning}
					{#if field}
						<mm-button
							slot="actions"
							size="sm"
							variant="secondary"
							onclick={() => ongoto?.(field.name)}
						>
							{m.pipelines_test_go_to_field({ label: field.label })}
						</mm-button>
					{/if}
				</mm-callout>
			{/each}
		{:else if result?.timed_out}
			<mm-callout
				tone="warning"
				heading={m.pipelines_test_timed_out({ seconds: Math.round(result.duration_ms / 1000) })}
			>
				{m.pipelines_test_timed_out_body()}
			</mm-callout>
		{:else if certificate?.changed}
			<mm-callout
				tone="danger"
				heading={certificate.ran_before
					? m.pipelines_certificate_ran_before()
					: certificate.trusted_by && certificate.trusted_at
						? m.pipelines_certificate_changed_by({
								name: certificate.trusted_by,
								date: formatDate(certificate.trusted_at)
							})
						: m.pipelines_certificate_changed()}
			>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					<span>
						{(certificate.ran_before
							? m.pipelines_certificate_ran_before_body
							: m.pipelines_certificate_changed_body)({
							product,
							where,
							label: certificateField?.label ?? ''
						})}
					</span>
					<mm-description-list layout="stacked">
						{#if certificate.trusted_fingerprint}
							<mm-description term={m.pipelines_certificate_trusted()} mono>
								<span class="fingerprint">{certificate.trusted_fingerprint}</span>
							</mm-description>
						{/if}
						<mm-description
							term={certificate.ran_before
								? m.pipelines_certificate_fingerprint()
								: m.pipelines_certificate_new()}
							mono
						>
							<span class="fingerprint">{certificate.fingerprint}</span>
						</mm-description>
					</mm-description-list>
				</div>
				{#if ongoto && certificateField}
					<mm-button
						slot="actions"
						size="sm"
						variant="secondary"
						onclick={() => ongoto?.(certificateField.name)}
					>
						{m.pipelines_test_go_to_field({ label: certificateField.label })}
					</mm-button>
				{/if}
			</mm-callout>
		{:else if certificate}
			<mm-callout tone="warning" heading={m.pipelines_certificate_unknown({ product })}>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					<span>{m.pipelines_certificate_unknown_body({ where })}</span>
					<mm-description-list layout="stacked">
						<mm-description term={m.pipelines_certificate_fingerprint()} mono>
							<span class="fingerprint">{certificate.fingerprint}</span>
						</mm-description>
					</mm-description-list>
				</div>
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					loading={testing}
					disabled={testing}
					onclick={() => certificate && ontrust?.(certificate.fingerprint)}
				>
					{m.pipelines_certificate_trust()}
				</mm-button>
				{@render status()}
			</mm-callout>
		{:else if result?.less_safe && onlesssafe}
			{@const change = result.less_safe}
			<mm-callout
				tone="warning"
				heading={change.reason === 'plaintext'
					? m.pipelines_test_plaintext()
					: m.pipelines_test_certificate_unchecked()}
			>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					<span>
						{change.reason === 'plaintext'
							? m.pipelines_test_plaintext_body()
							: m.pipelines_test_certificate_unchecked_body()}
					</span>
					<mm-text variant="mono-dense">{result.error}</mm-text>
				</div>
				<mm-button
					slot="actions"
					size="sm"
					variant="secondary"
					loading={testing}
					disabled={testing}
					onclick={() => onlesssafe(change)}
				>
					{change.reason === 'plaintext'
						? creates
							? m.pipelines_test_plaintext_create()
							: m.pipelines_test_plaintext_action()
						: creates
							? m.pipelines_test_certificate_unchecked_create()
							: m.pipelines_test_certificate_unchecked_action()}
				</mm-button>
				{@render status()}
			</mm-callout>
		{:else if result}
			{@const distrusted = result.identity_refused && onsteps}
			<mm-callout
				tone="danger"
				heading={distrusted ? m.signin_refused({ provider }) : m.pipelines_test_failed()}
			>
				<div class="mm-stack" style="--mm-gap: var(--space-3)">
					{#if creates}
						<span>{m.pipelines_test_failed_create()}</span>
					{/if}
					{#if result.error}
						<mm-text variant="mono-dense">{result.error}</mm-text>
					{/if}
				</div>
				{#if distrusted}
					<mm-button slot="actions" size="sm" variant="secondary" onclick={onsteps}>
						{m.signin_show_steps()}
					</mm-button>
				{/if}
			</mm-callout>
		{/if}
	</div>
{/if}

<style>
	.found {
		display: grid;
		gap: var(--space-3);
		scroll-margin-block: var(--space-6);
	}

	.fingerprint {
		overflow-wrap: anywhere;
	}
</style>
