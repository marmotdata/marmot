<script lang="ts">
	import '@marmotdata/elements/number-field.js';
	import { onMount } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { toasts } from '#lib/stores/toast.ts';
	import { AssistantError, getSettings, saveSettings } from '#lib/assistant/api.ts';

	// How long Ask Marmot keeps everyone's conversations. Without the assistant, or when it cannot be read, there is nothing to set.
	const MAX_DAYS = 365;

	let kept = $state(0);
	let invalid = $state(false);

	onMount(async () => {
		kept = await getSettings().then(
			(s) => s.retention_days,
			() => 0
		);
	});

	async function save(value: string) {
		const days = Number(value);
		invalid = !Number.isInteger(days) || days < 1 || days > MAX_DAYS;
		if (invalid || days === kept) return;
		try {
			kept = (await saveSettings({ retention_days: days })).retention_days;
			toasts.success(m.assistant_settings_saved());
		} catch (err) {
			toasts.error(
				(err instanceof AssistantError && err.detail) || m.assistant_settings_error_save()
			);
		}
	}
</script>

{#if kept}
	<mm-number-field
		label={m.assistant_settings_retention()}
		help={m.assistant_settings_retention_help()}
		unit={m.assistant_settings_days()}
		min={1}
		max={MAX_DAYS}
		no-steppers
		value={String(kept)}
		error={invalid ? m.assistant_settings_invalid() : ''}
		style="inline-size: min(28rem, 100%)"
		onmm-change={(e: CustomEvent<{ value: string }>) => save(e.detail.value)}
	></mm-number-field>
{/if}
