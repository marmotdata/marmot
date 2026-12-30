<script lang="ts">
	import { onMount } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { signInProviders } from './providers';

	// onready is called once it is known whether there are any buttons, also when that could not be read
	// instead shows them quietly, for a page whose own way in comes first
	// alone leaves out the line that leads to a form below
	let {
		onready,
		instead = false,
		alone = false
	}: { onready?: (any: boolean) => void; instead?: boolean; alone?: boolean } = $props();

	let enabled = $state<string[]>([]);

	// What the configuration calls a provider, where it says
	let names = $state<Record<string, string>>({});

	const providers = $derived(
		signInProviders
			.filter((p) => enabled.includes(p.id))
			.map((p) => ({ ...p, name: names[p.id] || p.name }))
	);

	// A failed lookup only hides the provider buttons; the username and password form still works
	onMount(async () => {
		try {
			const response = await fetchApi('/auth-providers', { skipAuth: true, prefix: '' });
			if (!response.ok) return;
			const data = await response.json();
			names = data.provider_names ?? {};
			enabled = data.enabled_providers ?? [];
		} catch {
			enabled = [];
		} finally {
			onready?.(providers.length > 0);
		}
	});

	function signInWith(provider: string) {
		window.location.href = `/auth/${provider}/login`;
	}
</script>

{#if instead}
	{#each providers as p (p.id)}
		<mm-button class="block" variant="ghost" onclick={() => signInWith(p.id)}>
			{p.name ? m.oauth_instead_with({ provider: p.name }) : m.oauth_instead_sso()}
		</mm-button>
	{/each}
{:else if providers.length}
	<div class="mm-stack" style="--mm-gap: var(--space-2)">
		{#each providers as p (p.id)}
			<mm-button class="block" onclick={() => signInWith(p.id)}>
				<mm-provider-logo slot="icon" provider={p.logo} size={16} decorative></mm-provider-logo>
				{p.name ? m.oauth_signin_with({ provider: p.name }) : m.oauth_signin_sso()}
			</mm-button>
		{/each}
	</div>
	{#if !alone}
		<div class="divider">
			<hr class="mm-rule" />
			<mm-text variant="caption" tone="secondary">{m.oauth_continue_with()}</mm-text>
			<hr class="mm-rule" />
		</div>
	{/if}
{/if}

<style>
	.block {
		display: flex;
	}
	/* The provider's name is the operator's own and may be long */
	.block::part(button) {
		block-size: auto;
		min-block-size: var(--mm-control, var(--control-h));
		padding-block: var(--space-2);
		line-height: 1.3;
		white-space: normal;
	}
	.block::part(label) {
		min-inline-size: 0;
		overflow-wrap: anywhere;
	}
	.divider {
		display: grid;
		grid-template-columns: 1fr auto 1fr;
		align-items: center;
		gap: var(--space-3);
	}
</style>
