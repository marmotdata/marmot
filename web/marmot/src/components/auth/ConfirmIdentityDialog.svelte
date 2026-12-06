<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { m } from '#lib/paraglide/messages.js';
	import {
		confirmWithPassword,
		confirmWithSSO,
		getStepUpMethods,
		StepUpError,
		type StepUpMethod,
		type StepUpMethods
	} from '#lib/auth/stepUpApi.ts';
	import '@marmotdata/elements/dialog.js';
	import '@marmotdata/elements/button.js';
	import '@marmotdata/elements/text-field.js';
	import '@marmotdata/elements/callout.js';
	import '@marmotdata/icons/define.js';
	import type { MmDialog } from '@marmotdata/elements/dialog.js';

	let { onDone }: { onDone: (confirmed: boolean) => void } = $props();

	let dialog = $state<MmDialog>();
	let data = $state<StepUpMethods | null>(null);
	let loadFailed = $state(false);
	let password = $state('');
	let passwordError = $state('');
	let ssoError = $state('');
	// The method being tried: 'password' or a provider
	let busy = $state('');
	let finished = false;

	let hasPassword = $derived(!!data?.methods.some((x) => x.type === 'password'));
	let onlySSO = $derived(data?.methods.length === 1 && data.methods[0]?.type === 'sso');

	onMount(async () => {
		try {
			data = await getStepUpMethods();
		} catch {
			loadFailed = true;
		}
		await tick();
		dialog?.show();
	});

	function finish(confirmed: boolean) {
		if (finished) return;
		finished = true;
		if (confirmed) dialog?.close();
		onDone(confirmed);
	}

	function providerName(method: StepUpMethod): string {
		return method.name || method.provider || '';
	}

	async function submitPassword(e?: Event) {
		e?.preventDefault();
		if (busy) return;
		if (!password) {
			passwordError = m.step_up_password_required();
			return;
		}
		busy = 'password';
		passwordError = '';
		try {
			await confirmWithPassword(password);
			finish(true);
		} catch (err) {
			const code = err instanceof StepUpError ? err.code : 'failed';
			passwordError =
				code === 'wrong_password'
					? m.step_up_wrong_password()
					: code === 'password_sign_in_off'
						? m.step_up_password_off()
						: code === 'rate_limited'
							? m.step_up_too_many()
							: m.step_up_failed();
		} finally {
			busy = '';
		}
	}

	async function signInWith(method: StepUpMethod) {
		if (busy || !method.provider) return;
		busy = method.provider;
		ssoError = '';
		try {
			await confirmWithSSO(method.provider);
			finish(true);
		} catch (err) {
			const code = err instanceof StepUpError ? err.code : 'failed';
			if (code === 'other_user') ssoError = m.step_up_other_user();
			else if (code === 'stale') ssoError = m.step_up_stale({ provider: providerName(method) });
			else if (code === 'rate_limited') ssoError = m.step_up_too_many();
			else if (code !== 'cancelled') ssoError = m.step_up_failed();
		} finally {
			busy = '';
		}
	}
</script>

<mm-dialog
	bind:this={dialog}
	heading={m.step_up_heading()}
	description={data?.name ? m.step_up_signed_in_as({ name: data.name }) : ''}
	size="sm"
	onmm-close={() => finish(false)}
>
	{#if loadFailed}
		<mm-callout tone="danger" heading={m.step_up_load_failed()}></mm-callout>
	{:else if data && data.methods.length === 0}
		<mm-callout tone="warning" heading={m.step_up_no_methods()}></mm-callout>
	{:else if data}
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			{#if ssoError}
				<mm-callout tone="danger" compact heading={ssoError}></mm-callout>
			{/if}
			{#each data.methods as method (method.type + (method.provider ?? ''))}
				{#if method.type === 'sso' && method.provider}
					<mm-button
						class="block"
						variant={onlySSO ? 'primary' : 'secondary'}
						loading={busy === method.provider}
						disabled={busy !== '' && busy !== method.provider}
						onclick={() => signInWith(method)}
					>
						<mm-provider-logo
							slot="icon"
							provider={method.provider}
							size={16}
							decorative
							mono={onlySSO}
						></mm-provider-logo>
						{m.step_up_continue_with({ provider: providerName(method) })}
					</mm-button>
				{:else if method.type === 'password'}
					<form onsubmit={submitPassword}>
						<mm-text-field
							type="password"
							label={m.step_up_password_label()}
							autocomplete="current-password"
							value={password}
							error={passwordError}
							required
							oninput={(e: Event) => (password = (e.target as HTMLInputElement).value)}
							onkeydown={(e: KeyboardEvent) => e.key === 'Enter' && submitPassword(e)}
						></mm-text-field>
					</form>
				{/if}
			{/each}
		</div>
	{/if}
	<mm-button slot="footer" data-close="cancel">{m.common_cancel()}</mm-button>
	{#if hasPassword}
		<mm-button
			slot="footer"
			variant="primary"
			loading={busy === 'password'}
			disabled={busy !== '' && busy !== 'password'}
			onclick={() => submitPassword()}>{m.step_up_confirm()}</mm-button
		>
	{/if}
</mm-dialog>

<style>
	.block {
		display: flex;
	}
</style>
