<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { m } from '#lib/paraglide/messages.js';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { shownName } from '#lib/models/form.ts';
	import { awaitsChoice } from '#lib/models/sensitive.ts';
	import {
		foundModels,
		getSensitiveData,
		listModels,
		type FoundModel,
		type ModelConnection,
		type SensitiveDataState
	} from '#lib/models/api.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import type ModelDialog from '#components/settings/models/ModelDialog.svelte';

	// Leads with a model that already runs on Marmot's machine, and without one with a key. Both go through the dialog of Settings, so what it asks of a model is asked here too.
	let { onconnected }: { onconnected: () => Promise<void> } = $props();

	const PATIENCE_MS = 1500;

	let Dialog = $state.raw<typeof ModelDialog>();
	let dialog = $state<ModelDialog>();
	let models = $state<ModelConnection[]>([]);
	let managed = $state(false);
	let rule = $state<SensitiveDataState>();
	let found = $state<FoundModel>();
	// Until it is known what was found nothing is offered, so that no button turns into another under someone's pointer
	let settled = $state(false);
	const own = ['localhost', '127.0.0.1', '[::1]'].includes(window.location.hostname);

	onMount(() => {
		const stop = new AbortController();
		const patience = setTimeout(() => (settled = true), PATIENCE_MS);
		void (async () => {
			const looked = foundModels(stop.signal).catch(() => ({ models: [] }));
			// The form says itself what is wrong with a model, so without these it only asks where one runs
			[{ models, managed }, rule, Dialog] = await Promise.all([
				listModels('').catch(() => ({ models: [], managed: false })),
				getSensitiveData('').catch(() => undefined),
				import('#components/settings/models/ModelDialog.svelte').then((d) => d.default)
			]);
			const usable = (await looked).models.find((f) => !f.too_small);
			if (!settled) found = usable;
			settled = true;
		})();
		return () => {
			stop.abort();
			clearTimeout(patience);
		};
	});

	function label(f: FoundModel): string {
		const model = shownName(f.model);
		if (!f.here) return m.models_use_from({ model, service: f.service });
		return own ? m.models_use_here({ model }) : m.models_use_on_server({ model });
	}

	async function saved(conn: ModelConnection) {
		if (conn.last_test_ok === false) toasts.warning(m.models_saved_failing({ name: conn.name }));
		else toasts.success(m.models_created({ name: conn.name }));
		models = [...models, conn];
		await onconnected();
	}
</script>

{#if assistant.availability === 'no_default'}
	<p>{m.assistant_no_default_body()}</p>
	<div>
		<mm-button variant="primary" href={resolve('/settings/models')}>
			{m.assistant_no_default_action()}
		</mm-button>
	</div>
{:else if managed}
	<p>{m.home_step_model_config()}</p>
{:else}
	<p>{m.assistant_no_model_body()}</p>
	<div class="ways">
		{#if settled && Dialog}
			{#if found}
				{@const picked = found}
				<mm-button variant="primary" icon="bolt" onclick={() => dialog?.open(null, picked)}>
					{label(picked)}
				</mm-button>
			{/if}
			<mm-button variant={found ? 'secondary' : 'primary'} onclick={() => dialog?.open(null)}>
				{found ? m.home_step_model_other() : m.assistant_no_model_action()}
			</mm-button>
		{/if}
	</div>
{/if}

{#if Dialog && !managed}
	<Dialog
		bind:this={dialog}
		{models}
		allowed={rule?.allowed}
		asksLocation={!!rule && (rule.allowed !== 'any' || awaitsChoice(rule))}
		onSaved={saved}
	/>
{/if}

<style>
	p {
		margin: calc(-1 * var(--space-2)) 0 0;
		font: var(--text-dense);
		color: var(--mm-text-2);
	}
	.ways {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
		min-block-size: 2.25rem;
	}
</style>
