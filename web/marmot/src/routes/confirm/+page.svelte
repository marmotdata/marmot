<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { replaceState } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import AuthSheet from '#components/auth/AuthSheet.svelte';
	import TOTPChallenge from '#components/auth/TOTPChallenge.svelte';
	import { m } from '#lib/paraglide/messages.js';
	import { userProfile } from '#lib/stores/user.ts';
	import {
		cleanPurposeName,
		confirmWithPassword,
		confirmWithTOTP,
		getStepUpMethods,
		redeemHandoff,
		safeReturnPath,
		startSSO,
		StepUpError,
		tellOpener,
		type StepUpErrorCode,
		type StepUpMethod,
		type StepUpMethods
	} from '#lib/auth/stepUpApi.ts';
	import type { MmTextField } from '@marmotdata/elements/text-field.js';

	// Confirm it's you, as a page of its own: in a small window over the page that asked, which it tells and closes, or with ?return in the same tab, which it goes back to. Going back never does the action: the person sees it and clicks again.

	const PROVIDER_KEY = 'marmot:step-up-provider';

	// What it is for comes from the URL, so only a known kind gets words and the name is only ever text
	const purposeWords = new Map<string, (name: string) => string>([
		['password', () => m.step_up_for_password()],
		['chat_token', () => m.step_up_for_chat_token()],
		['chat_link', () => m.step_up_for_chat_link()],
		['approve', (name) => (name ? m.assistant_confirm_approve({ name }) : '')]
	]);

	const params = page.url.searchParams;
	const purpose =
		purposeWords.get(params.get('for') ?? '')?.(cleanPurposeName(params.get('name'))) ?? '';
	const rawReturn = params.get('return');
	const sameTab = rawReturn !== null;
	const returnTo = safeReturnPath(rawReturn) ? rawReturn : '/';
	const outcome = params.get('step_up');
	// This page's own address without the outcome, for a provider sign-in to come back to
	const self =
		`/confirm?${new URLSearchParams([...params].filter(([key]) => key !== 'step_up'))}` as '/confirm';

	let data = $state<StepUpMethods | null>(null);
	let loadFailed = $state(false);
	let password = $state('');
	let passwordError = $state('');
	// Set when the password was right and the second factor is still due
	let mfaToken = $state('');
	let codeError = $state('');
	let error = $state('');
	// The method being tried: 'password' or a provider
	let busy = $state('');
	let done = $state(false);
	let passwordInput = $state<MmTextField>();

	let ssoMethods = $derived(data?.methods.filter((x) => x.type === 'sso' && x.provider) ?? []);
	let hasPassword = $derived(!!data?.methods.some((x) => x.type === 'password'));
	let who = $derived($userProfile?.name || $userProfile?.username || data?.name || '');

	function providerName(method: StepUpMethod | undefined): string {
		return method?.name || method?.provider || '';
	}

	function ssoErrorWords(code: string): string {
		if (code === 'other_user') return m.step_up_other_user();
		if (code === 'stale') {
			let id = '';
			try {
				id = sessionStorage.getItem(PROVIDER_KEY) ?? '';
			} catch {
				// Without sessionStorage the first provider stands in.
			}
			const method = ssoMethods.find((x) => x.provider === id) ?? ssoMethods[0];
			return m.step_up_stale({ provider: providerName(method) });
		}
		if (code === 'rate_limited') return m.step_up_too_many();
		return m.step_up_failed();
	}

	onMount(async () => {
		if (outcome !== null) replaceState(resolve(self), {});
		try {
			data = await getStepUpMethods();
		} catch {
			loadFailed = true;
			return;
		}
		if (outcome === 'done') {
			await confirmed();
			return;
		}
		if (outcome !== null) error = ssoErrorWords(outcome);
		if (hasPassword) {
			await customElements.whenDefined('mm-text-field');
			await tick();
			passwordInput?.focus();
		}
	});

	async function confirmed() {
		if (!sameTab) {
			tellOpener(true);
			window.close();
			// Still open: this page was not opened by another, so there is nothing to go back to
			done = true;
			return;
		}
		busy = 'done';
		try {
			await redeemHandoff();
		} catch (err) {
			busy = '';
			mfaToken = '';
			error = ssoErrorWords(err instanceof StepUpError ? err.code : 'failed');
			return;
		}
		window.location.replace(returnTo);
	}

	function cancel() {
		if (sameTab) {
			window.location.replace(returnTo);
			return;
		}
		tellOpener(false, 'cancelled');
		window.close();
		window.location.replace('/');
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
		error = '';
		let token: string | null;
		try {
			token = await confirmWithPassword(password);
		} catch (err) {
			const code: StepUpErrorCode = err instanceof StepUpError ? err.code : 'failed';
			passwordError =
				code === 'wrong_password'
					? m.step_up_wrong_password()
					: code === 'password_sign_in_off'
						? m.step_up_password_off()
						: code === 'rate_limited'
							? m.step_up_too_many()
							: m.step_up_failed();
			busy = '';
			return;
		}
		password = '';
		busy = '';
		if (token) {
			codeError = '';
			mfaToken = token;
			return;
		}
		await confirmed();
	}

	async function submitCode(code: string) {
		if (busy) return;
		busy = 'totp';
		codeError = '';
		try {
			await confirmWithTOTP(mfaToken, code);
		} catch (err) {
			const failure: StepUpErrorCode = err instanceof StepUpError ? err.code : 'failed';
			busy = '';
			if (failure === 'totp_expired') {
				mfaToken = '';
				passwordError = m.step_up_totp_expired();
				await tick();
				passwordInput?.focus();
				return;
			}
			codeError =
				failure === 'wrong_totp'
					? m.step_up_wrong_totp()
					: failure === 'rate_limited'
						? m.totp_rate_limited()
						: m.step_up_failed();
			return;
		}
		busy = '';
		await confirmed();
	}

	async function signInWith(method: StepUpMethod) {
		if (busy || !method.provider) return;
		busy = method.provider;
		error = '';
		try {
			sessionStorage.setItem(PROVIDER_KEY, method.provider);
		} catch {
			// Only used to name the provider if it fails.
		}
		try {
			await startSSO(method.provider, resolve(self));
		} catch (err) {
			busy = '';
			error = ssoErrorWords(err instanceof StepUpError ? err.code : 'failed');
		}
	}
</script>

<svelte:head>
	<title>{m.step_up_heading()}</title>
</svelte:head>

<AuthSheet>
	<mm-heading level={1} variant="display-title">{m.step_up_heading()}</mm-heading>
	{#if who}
		<mm-owner-chip name={who} email={$userProfile?.email ?? ''} avatar-size={24}></mm-owner-chip>
	{/if}
	{#if purpose}
		<mm-text variant="body" tone="secondary" block>{purpose}</mm-text>
	{/if}

	{#if done}
		<mm-callout tone="success" heading={m.step_up_done()}></mm-callout>
	{:else if loadFailed}
		<mm-callout tone="danger" heading={m.step_up_load_failed()}></mm-callout>
		<mm-button onclick={cancel}>{m.common_cancel()}</mm-button>
	{:else if !data}
		<mm-skeleton loading count={2}></mm-skeleton>
	{:else if data.methods.length === 0}
		<mm-callout tone="warning" heading={m.step_up_no_methods()}></mm-callout>
		<mm-button onclick={cancel}>{m.common_cancel()}</mm-button>
	{:else if mfaToken}
		<mm-text variant="body" tone="secondary" block>{m.totp_login_help()}</mm-text>
		{#if codeError}
			<mm-callout tone="danger" compact urgent>{codeError}</mm-callout>
		{/if}
		<TOTPChallenge verify={submitCode} loading={busy === 'done'} />
		<mm-button variant="ghost" disabled={busy !== ''} onclick={cancel}>
			{m.common_cancel()}
		</mm-button>
	{:else}
		{#if error}
			<mm-callout tone="danger" compact urgent>{error}</mm-callout>
		{/if}
		{#if ssoMethods.length}
			<div class="mm-stack" style="--mm-gap: var(--space-2)">
				{#each ssoMethods as method, i (method.provider)}
					<!-- Without a password, the first provider is the way through -->
					<mm-button
						class="block"
						variant={!hasPassword && i === 0 ? 'primary' : 'secondary'}
						loading={busy === method.provider}
						disabled={busy !== '' && busy !== method.provider}
						onclick={() => signInWith(method)}
					>
						<mm-provider-logo
							slot="icon"
							provider={method.provider}
							size={16}
							decorative
							mono={!hasPassword && i === 0}
						></mm-provider-logo>
						{m.step_up_continue_with({ provider: providerName(method) })}
					</mm-button>
				{/each}
			</div>
		{/if}
		{#if ssoMethods.length && hasPassword}
			<div class="divider">
				<hr class="mm-rule" />
				<mm-text variant="caption" tone="secondary">{m.step_up_or_password()}</mm-text>
				<hr class="mm-rule" />
			</div>
		{/if}
		{#if hasPassword}
			<form class="mm-stack fields" onsubmit={submitPassword}>
				<mm-text-field
					bind:this={passwordInput}
					name="password"
					type="password"
					label={m.step_up_password_label()}
					autocomplete="current-password"
					value={password}
					error={passwordError}
					required
					oninput={(e: Event) => (password = (e.target as HTMLInputElement).value)}
				></mm-text-field>
				<mm-button
					class="block"
					variant="primary"
					type="submit"
					loading={busy === 'password'}
					disabled={busy !== '' && busy !== 'password'}
				>
					{m.step_up_confirm()}
				</mm-button>
			</form>
		{/if}
		<mm-button variant="ghost" disabled={busy === 'done'} onclick={cancel}>
			{m.common_cancel()}
		</mm-button>
	{/if}
</AuthSheet>

<style>
	.fields {
		--mm-gap: var(--space-4);
	}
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
