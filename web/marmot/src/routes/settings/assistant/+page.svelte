<script lang="ts">
	import '@marmotdata/elements/number-field.js';
	import { onMount } from 'svelte';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import {
		AssistantError,
		getSettings,
		saveSettings,
		type AssistantSettings
	} from '#lib/assistant/api.ts';

	// How Ask Marmot works for everyone: for now, how long conversations are kept after their last message
	const MIN_DAYS = 1;
	const MAX_DAYS = 365;

	let settings = $state<AssistantSettings | null>(null);
	let days = $state('');
	let loadError = $state(false);
	let off = $state(false);
	let saving = $state(false);
	let invalid = $state(false);

	async function load() {
		loadError = false;
		try {
			settings = await getSettings();
			days = String(settings.retention_days);
		} catch (err) {
			// An instance without the assistant has no settings for it
			if (err instanceof AssistantError && err.code === 'not_found') off = true;
			else loadError = true;
		}
	}

	onMount(load);

	async function save() {
		const n = Number(days);
		invalid = !days.trim() || !Number.isInteger(n) || n < MIN_DAYS || n > MAX_DAYS;
		if (invalid) return;
		saving = true;
		try {
			settings = await saveSettings({ retention_days: n });
			toasts.success(m.assistant_settings_saved());
		} catch (err) {
			toasts.error(
				(err instanceof AssistantError && err.detail) || m.assistant_settings_error_save()
			);
		} finally {
			saving = false;
		}
	}
</script>

<svelte:head>
	<title>{m.assistant_settings()} · {m.settings_title()}</title>
</svelte:head>

<div class="mm-stack">
	<mm-page-header heading={m.assistant_settings()} description={m.assistant_settings_description()}
	></mm-page-header>

	{#if off}
		<mm-callout tone="info" compact heading={m.assistant_settings_off()}></mm-callout>
	{:else if loadError}
		<mm-callout tone="danger" heading={m.assistant_settings_error_load()}>
			<mm-button slot="actions" size="sm" onclick={load}>{m.common_retry()}</mm-button>
		</mm-callout>
	{:else if !settings}
		<mm-skeleton loading count={2}></mm-skeleton>
	{:else}
		<form
			class="mm-stack"
			onsubmit={(e) => {
				e.preventDefault();
				save();
			}}
		>
			<mm-number-field
				class="retention"
				label={m.assistant_settings_retention()}
				help={m.assistant_settings_retention_help()}
				unit={m.assistant_settings_days()}
				min={MIN_DAYS}
				max={MAX_DAYS}
				value={days}
				error={invalid ? m.assistant_settings_invalid() : ''}
				onmm-input={(e: CustomEvent<MmValueDetail>) => {
					days = e.detail.value;
					invalid = false;
				}}
			></mm-number-field>
			<div>
				<mm-button type="submit" variant="primary" loading={saving}>
					{m.assistant_settings_save()}
				</mm-button>
			</div>
		</form>
	{/if}
</div>

<style>
	.retention {
		inline-size: 14rem;
	}
</style>
