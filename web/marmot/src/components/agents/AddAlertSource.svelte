<script lang="ts">
	import { untrack } from 'svelte';
	import '@marmotdata/elements/drawer.js';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { ApiError } from '#lib/stores/toast.ts';
	import { alertProviderName } from '#lib/agents/events.ts';
	import {
		createAlertSource,
		type AlertProvider,
		type AlertSourceSecret as Fresh
	} from '#lib/agents/api.ts';
	import AlertSourceSecret from './AlertSourceSecret.svelte';

	// Adds an alert source, or shows a replaced secret: the one moment its address and secret are both on screen.
	let {
		provider: asked = '',
		secret = null,
		onclose,
		oncreated
	}: {
		/** The system to start on, when a link asked for one. */
		provider?: string;
		/** A secret just replaced, to show instead of the form. */
		secret?: Fresh | null;
		onclose: () => void;
		oncreated?: () => void;
	} = $props();

	const PROVIDERS: AlertProvider[] = ['alertmanager', 'grafana', 'datadog', 'generic'];

	let provider = $state<AlertProvider>(
		untrack(() => PROVIDERS.find((p) => p === asked) ?? 'alertmanager')
	);
	let name = $state('');
	let nameError = $state('');
	let error = $state('');
	let needsKey = $state(false);
	let saving = $state(false);
	let fresh = $state<Fresh | null>(untrack(() => secret));

	async function create(e: Event) {
		e.preventDefault();
		if (saving) return;
		nameError = name.trim() ? '' : m.alert_sources_name_required();
		error = '';
		needsKey = false;
		if (nameError) return;
		saving = true;
		try {
			fresh = await createAlertSource(name.trim(), provider);
			oncreated?.();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'needs_encryption_key') needsKey = true;
			else if (err instanceof ApiError && err.code === 'name_taken') nameError = err.message;
			else error = err instanceof Error ? err.message : m.agents_alert_sources_error_save();
		} finally {
			saving = false;
		}
	}
</script>

<mm-drawer
	open
	heading={fresh
		? m.agents_alert_sources_secret_heading({ name: fresh.name })
		: m.alert_sources_add_heading()}
	onmm-close={onclose}
>
	{#if fresh}
		<AlertSourceSecret {fresh} />
	{:else}
		<form
			id="add-alert-source"
			class="mm-stack"
			style="--mm-gap: var(--space-4)"
			novalidate
			onsubmit={create}
		>
			{#if needsKey}
				<mm-callout tone="warning" heading={m.alert_sources_needs_key_heading()}>
					{m.alert_sources_needs_key_body()}
				</mm-callout>
			{:else if error}
				<mm-callout tone="danger" heading={m.agents_alert_sources_error_save()}>{error}</mm-callout>
			{/if}
			<mm-select
				label={m.alert_sources_provider()}
				value={provider}
				onmm-change={(e: CustomEvent<MmValueDetail>) =>
					(provider = e.detail.value as AlertProvider)}
			>
				{#each PROVIDERS as p (p)}
					<mm-option value={p} label={alertProviderName(p)}></mm-option>
				{/each}
			</mm-select>
			<mm-text-field
				label={m.common_name()}
				required
				value={name}
				error={nameError}
				help={m.alert_sources_name_help()}
				onmm-input={(e: CustomEvent<MmValueDetail>) => (name = e.detail.value)}
			></mm-text-field>
		</form>
	{/if}
	{#if fresh}
		<mm-button slot="footer" variant="primary" onclick={onclose}>
			{m.agents_alert_sources_done()}
		</mm-button>
	{:else}
		<mm-button slot="footer" data-close="cancel">{m.common_cancel()}</mm-button>
		<mm-button
			slot="footer"
			variant="primary"
			type="submit"
			form="add-alert-source"
			loading={saving}
			disabled={saving}
		>
			{m.alert_sources_add()}
		</mm-button>
	{/if}
</mm-drawer>
