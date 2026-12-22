<script lang="ts">
	import { resolve } from '$app/paths';
	import type { MmValueDetail } from '@marmotdata/elements/classes/form-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { createAlertSource } from '#lib/agents/api.ts';
	import { alertProviderName, isGenericWebhook } from '#lib/agents/events.ts';
	import type { AlertProvider, AlertSourceSecret as Fresh, EventSource } from '#lib/agents/api.ts';
	import AlertSourceSecret from './AlertSourceSecret.svelte';

	// Setting up an alerting system where it is chosen, so an agent never waits on a trip to settings. A system Marmot can read through a connected source (Grafana) is connected like any source; the others, or a person who wants alerts the moment they fire, get an address and secret here.
	let {
		source,
		canSetUp,
		onready
	}: {
		source: EventSource;
		/** The viewer may set up alert sources. */
		canSetUp: boolean;
		/** Something was set up or connected: the sources are read again. */
		onready: () => void | Promise<void>;
	} = $props();

	let system = $derived(alertProviderName(source.plugin ?? ''));
	let generic = $derived(isGenericWebhook(source));
	let webhook = $state(false);
	let name = $state('');
	let nameError = $state('');
	let busy = $state(false);
	let checking = $state(false);
	let fresh = $state<Fresh | null>(null);
	let showForm = $derived(canSetUp && (!source.connect || webhook));

	async function create(e: Event) {
		e.preventDefault();
		const chosen = name.trim() || system;
		busy = true;
		nameError = '';
		try {
			fresh = await createAlertSource(chosen, source.plugin as AlertProvider);
		} catch (err) {
			nameError = err instanceof Error ? err.message : m.agents_alert_sources_error_save();
		} finally {
			busy = false;
		}
	}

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
	{#if fresh}
		<AlertSourceSecret {fresh} ondone={() => onready()} />
	{:else}
		{#if source.connect}
			<div class="buttons">
				<mm-button
					variant="primary"
					target="_blank"
					href={`${resolve('/pipelines/new')}?plugin=${encodeURIComponent(source.connect)}`}
				>
					<mm-provider-logo slot="icon" provider={source.plugin} size="16" decorative mono
					></mm-provider-logo>{m.agents_alert_setup_connect_button({ system })}
				</mm-button>
				<mm-button variant="ghost" icon="refresh" loading={checking} onclick={checkAgain}>
					{m.agents_alert_setup_check_again()}
				</mm-button>
				{#if canSetUp && !webhook}
					<mm-button variant="ghost" onclick={() => (webhook = true)}>
						{m.agents_alert_setup_webhook_instead()}
					</mm-button>
				{/if}
			</div>
		{:else if !canSetUp}
			<mm-text variant="dense" tone="secondary" block>
				{generic ? m.agents_webhook_ask_admin() : m.agents_alert_setup_ask_admin({ system })}
			</mm-text>
		{/if}
		{#if showForm}
			<form class="form" onsubmit={create} novalidate>
				{#if !source.connect}
					<mm-text variant="dense" block>
						{generic ? m.agents_webhook_intro() : m.agents_alert_setup_webhook({ system })}
					</mm-text>
				{/if}
				<mm-text-field
					label={m.agents_alert_sources_name()}
					placeholder={system}
					value={name}
					error={nameError}
					style="inline-size: min(20rem, 100%)"
					onmm-input={(e: CustomEvent<MmValueDetail>) => (name = e.detail.value)}
				></mm-text-field>
				<div>
					<mm-button
						type="submit"
						variant={source.connect ? 'secondary' : 'primary'}
						loading={busy}
						disabled={busy}
					>
						{generic ? m.agents_webhook_create() : m.agents_alert_setup_create({ system })}
					</mm-button>
				</div>
			</form>
		{/if}
	{/if}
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
	.form {
		display: grid;
		gap: var(--space-3);
		justify-items: start;
	}
</style>
