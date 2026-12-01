<script lang="ts">
	import '@marmotdata/elements/code-sample.js';
	import { onMount } from 'svelte';
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';

	let {
		enrollmentToken = null,
		onEnrolled
	}: { enrollmentToken?: string | null; onEnrolled?: (token: string) => void } = $props();

	let status = $state<{ local: boolean; enabled: boolean; recovery_remaining: number } | null>(
		null
	);
	let setup = $state<{ secret: string; uri: string; qr: string } | null>(null);
	let password = $state('');
	let code = $state('');
	let recovery = $state<string[]>([]);
	let enrollmentAccessToken = $state('');
	let busy = $state(false);
	let required = $state(false);
	let error = $state('');
	let action = $state<'setup' | 'disable' | 'recovery' | null>(null);

	const valueOf = (e: Event) => (e.target as HTMLInputElement).value;

	onMount(async () => {
		if (enrollmentToken) {
			status = { local: true, enabled: false, recovery_remaining: 0 };
			action = 'setup';
			return;
		}
		try {
			const config = await fetch('/auth-providers');
			if (!config.ok) return;
			const flags = await config.json();
			if (!flags.totp_enabled) return;
			required = !!flags.totp_required;
			const response = await fetch('/api/v1/users/totp', {
				headers: { Authorization: `Bearer ${auth.getToken() || ''}` }
			});
			if (!response.ok) throw new Error(m.totp_error());
			status = await response.json();
		} catch {
			error = m.totp_error();
		}
	});

	async function submit(e: Event) {
		e.preventDefault();
		if (!action || busy) return;
		busy = true;
		error = '';
		const path = enrollmentToken
			? setup
				? '/users/login/totp/confirm'
				: '/users/login/totp/setup'
			: setup
				? '/users/totp/confirm'
				: action === 'disable'
					? '/users/totp'
					: `/users/totp/${action}`;
		try {
			// Not fetchApi: a wrong password or code answers 401, which fetchApi treats as a lost session
			const response = await fetch(`/api/v1${path}`, {
				method: action === 'disable' ? 'DELETE' : 'POST',
				headers: {
					'Content-Type': 'application/json',
					'X-Marmot-Client': 'web',
					...(enrollmentToken ? {} : { Authorization: `Bearer ${auth.getToken() || ''}` })
				},
				body: JSON.stringify({ password, code: code.trim(), mfa_token: enrollmentToken })
			});
			if (!response.ok)
				throw new Error(
					response.status === 503
						? m.totp_unavailable()
						: response.status === 429
							? m.totp_rate_limited()
							: m.totp_invalid_code()
				);
			const result = await response.json();
			if (result.secret) {
				setup = result;
			} else {
				if (result.access_token) {
					// During sign-in the token waits until the codes are saved, or the layout would leave the page
					if (enrollmentToken) enrollmentAccessToken = result.access_token;
					else auth.setToken(result.access_token);
				}
				recovery = result.recovery_codes || [];
				if (status)
					status = {
						...status,
						enabled: action !== 'disable',
						recovery_remaining: recovery.length
					};
				setup = null;
				action = null;
			}
		} catch (err) {
			error = err instanceof Error ? err.message : m.totp_error();
		} finally {
			busy = false;
			password = '';
			code = '';
		}
	}

	function cancel() {
		action = null;
		setup = null;
		password = '';
		code = '';
		error = '';
	}

	function savedCodes() {
		recovery = [];
		if (enrollmentAccessToken) onEnrolled?.(enrollmentAccessToken);
	}
</script>

{#snippet body()}
	{#if error}<mm-callout tone="danger" compact urgent>{error}</mm-callout>{/if}
	{#if recovery.length}
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			<mm-callout tone="warning" heading={m.totp_recovery_heading()}
				>{m.totp_recovery_help()}</mm-callout
			>
			<mm-code-sample
				wrap
				language="text"
				filename={m.totp_recovery_heading()}
				code={recovery.join('\n')}
			></mm-code-sample>
			<div>
				<mm-button variant="primary" onclick={savedCodes}>{m.totp_saved_codes()}</mm-button>
			</div>
		</div>
	{:else if action}
		<form class="mm-stack fields" onsubmit={submit}>
			{#if setup}
				<mm-text variant="body" block>{m.totp_scan_help()}</mm-text>
				{#if setup.qr}<img src={setup.qr} alt={m.totp_qr_alt()} width="200" height="200" />{/if}
				<mm-code-sample wrap language="text" label={m.totp_secret_label()} code={setup.secret}
				></mm-code-sample>
			{:else if !enrollmentToken}
				<mm-text-field
					label={m.login_password_label()}
					type="password"
					autocomplete="current-password"
					value={password}
					required
					oninput={(e: Event) => (password = valueOf(e))}
				></mm-text-field>
			{/if}
			{#if setup || action !== 'setup'}
				<mm-text-field
					label={setup ? m.totp_app_code() : m.totp_code()}
					autocomplete="one-time-code"
					mono
					value={code}
					required
					oninput={(e: Event) => (code = valueOf(e))}
				></mm-text-field>
			{/if}
			<div class="mm-cluster" style="--mm-gap: var(--space-3)">
				<mm-button
					variant={action === 'disable' && !setup ? 'danger' : 'primary'}
					type="submit"
					loading={busy}
					>{setup
						? m.totp_verify()
						: action === 'disable'
							? m.totp_disable()
							: action === 'recovery'
								? m.totp_regenerate()
								: m.totp_setup()}</mm-button
				>
				{#if !enrollmentToken}
					<mm-button variant="ghost" disabled={busy} onclick={cancel}>{m.common_cancel()}</mm-button
					>
				{/if}
			</div>
		</form>
	{:else if status?.enabled}
		<mm-text variant="body" block
			>{m.totp_enabled({ count: String(status.recovery_remaining) })}</mm-text
		>
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-button onclick={() => (action = 'recovery')}>{m.totp_regenerate()}</mm-button>
			{#if !required}
				<mm-button variant="ghost" onclick={() => (action = 'disable')}
					>{m.totp_disable()}</mm-button
				>
			{/if}
		</div>
	{:else if status}
		<div>
			<mm-button variant="primary" icon="shield" onclick={() => (action = 'setup')}
				>{m.totp_setup()}</mm-button
			>
		</div>
	{/if}
{/snippet}

{#if enrollmentToken}
	<div class="mm-stack" style="--mm-gap: var(--space-4)">{@render body()}</div>
{:else if status?.local}
	<mm-section heading={m.totp_title()} description={m.totp_local_help()}>
		<div class="mm-stack" style="--mm-gap: var(--space-4)">{@render body()}</div>
	</mm-section>
{:else if error}
	<mm-callout tone="danger" compact>{error}</mm-callout>
{/if}

<style>
	.fields {
		--mm-gap: var(--space-4);
		max-width: 32rem;
	}
</style>
