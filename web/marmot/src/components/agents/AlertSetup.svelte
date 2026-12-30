<script lang="ts">
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { alertProviderName, isGenericWebhook } from '#lib/agents/events.ts';
	import type { EventSource } from '#lib/agents/api.ts';

	// What an alerting system needs before an agent can start from it: a connected source where Marmot can read its alerts, or an alert source, which administrators set up in Settings. Both open beside this page, so the agent being written stays.
	let {
		source,
		canSetUp,
		onready
	}: {
		source: EventSource;
		/** The viewer may set up alert sources. */
		canSetUp: boolean;
		/** Reads the sources again. */
		onready: () => void | Promise<void>;
	} = $props();

	let system = $derived(alertProviderName(source.plugin ?? ''));
	let generic = $derived(isGenericWebhook(source));
	let checking = $state(false);

	async function checkAgain() {
		checking = true;
		try {
			await onready();
		} finally {
			checking = false;
		}
	}
</script>

<div class="setup">
	{#if !source.connect}
		<mm-text variant="dense" tone="secondary" block>
			{#if canSetUp}
				{generic ? m.agents_webhook_intro() : m.agents_alert_setup_webhook({ system })}
			{:else}
				{generic ? m.agents_webhook_ask_admin() : m.agents_alert_setup_ask_admin({ system })}
			{/if}
		</mm-text>
	{/if}
	<div class="buttons">
		{#if source.connect}
			<mm-button
				variant="secondary"
				target="_blank"
				href={`${resolve('/pipelines/new')}?plugin=${encodeURIComponent(source.connect)}`}
			>
				<mm-provider-logo slot="icon" provider={source.plugin} size="16" decorative mono
				></mm-provider-logo>{m.agents_alert_setup_connect_button({ system })}
			</mm-button>
		{:else if canSetUp}
			<mm-button
				variant="secondary"
				icon="open-in-new"
				target="_blank"
				href={`${resolve('/settings/alert-sources')}?add=${encodeURIComponent(source.plugin ?? '')}`}
			>
				{m.agents_alert_setup_open_settings()}
			</mm-button>
		{/if}
		<mm-button variant="ghost" icon="refresh" loading={checking} onclick={checkAgain}>
			{m.agents_alert_setup_check_again()}
		</mm-button>
	</div>
</div>

<style>
	.setup {
		display: grid;
		gap: var(--space-3);
		justify-items: start;
	}
	.buttons {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
