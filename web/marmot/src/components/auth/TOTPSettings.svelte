<script lang="ts">
	import { onMount } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import UnlinksChatNote from '#components/chat/UnlinksChatNote.svelte';
	import { m } from '#lib/paraglide/messages.js';

	let {
		enrollmentToken = null,
		onEnrolled
	}: { enrollmentToken?: string | null; onEnrolled?: () => void } = $props();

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
			const response = await fetchApi('/users/totp');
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
			(e.target as HTMLFormElement | null)?.reset?.();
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
		if (enrollmentAccessToken) auth.setToken(enrollmentAccessToken);
		onEnrolled?.();
	}
</script>

{#snippet body()}
	{#if error}<mm-callout tone="danger" compact urgent>{error}</mm-callout>{/if}
	{#if recovery.length}
		<div class="mm-stack" style="--mm-gap: var(--space-4)">
			<mm-text variant="body" block>{m.totp_recovery_help()}</mm-text>
			<div class="codes">
				<ul class="mm-mono">
					{#each recovery as item (item)}<li>{item}</li>{/each}
				</ul>
				<mm-copy-button value={recovery.join('\n')} label={m.common_copy()}></mm-copy-button>
			</div>
			<div>
				<mm-button variant={enrollmentToken ? 'primary' : 'secondary'} onclick={savedCodes}>
					{m.totp_saved_codes()}
				</mm-button>
			</div>
		</div>
	{:else if action}
		<form class="mm-stack fields" onsubmit={submit}>
			{#if setup}
				<mm-text variant="body" block>{m.totp_scan_help()}</mm-text>
				{#if setup.qr}<img src={setup.qr} alt={m.totp_qr_alt()} width="200" height="200" />{/if}
				<div class="mm-cluster" style="--mm-gap: var(--space-2)">
					<code class="mm-mono secret">{setup.secret}</code>
					<mm-copy-button value={setup.secret} label={m.common_copy()}></mm-copy-button>
				</div>
			{:else if !enrollmentToken}
				<mm-text-field
					label={m.login_password_label()}
					type="password"
					autocomplete="current-password"
					required
					oninput={(e: Event) => (password = valueOf(e))}
				></mm-text-field>
			{/if}
			{#if setup || action !== 'setup'}
				<mm-text-field
					label={m.totp_code()}
					autocomplete="one-time-code"
					mono
					required
					oninput={(e: Event) => (code = valueOf(e))}
				></mm-text-field>
			{/if}
			{#if !enrollmentToken && action !== 'recovery'}<UnlinksChatNote />{/if}
			<div class="mm-cluster" style="--mm-gap: var(--space-3)">
				<mm-button
					variant={action === 'disable' && !setup
						? 'danger'
						: enrollmentToken
							? 'primary'
							: 'secondary'}
					icon={action === 'disable' && !setup ? 'lock-open' : ''}
					type="submit"
					loading={busy}
				>
					{setup
						? m.totp_verify()
						: action === 'disable'
							? m.totp_disable()
							: action === 'recovery'
								? m.totp_regenerate()
								: m.totp_setup()}
				</mm-button>
				{#if !enrollmentToken}
					<mm-button variant="ghost" disabled={busy} onclick={cancel}>
						{m.common_cancel()}
					</mm-button>
				{/if}
			</div>
		</form>
	{:else if status?.enabled}
		<mm-text variant="body" block>
			{m.totp_enabled({ count: String(status.recovery_remaining) })}
		</mm-text>
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-button onclick={() => (action = 'recovery')}>{m.totp_regenerate()}</mm-button>
			{#if !required}
				<mm-button variant="ghost" onclick={() => (action = 'disable')}>
					{m.totp_disable()}
				</mm-button>
			{/if}
		</div>
	{:else if status}
		<div>
			<mm-button variant="secondary" icon="shield" onclick={() => (action = 'setup')}>
				{m.totp_setup()}
			</mm-button>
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
	.codes {
		display: flex;
		align-items: start;
		gap: var(--space-2);
		max-width: 32rem;
		padding: var(--space-3) var(--space-4);
		border: 1px solid var(--mm-rule);
		border-radius: var(--radius-md);
		background: var(--mm-sunken);
	}
	.codes ul {
		flex: 1;
		margin: 0;
		padding: 0;
		list-style: none;
		user-select: all;
	}
	.secret {
		overflow-wrap: anywhere;
		user-select: all;
	}
	img {
		border-radius: var(--radius-md);
		/* design-check-allow raw-colour: a QR code needs a white quiet zone to scan in either theme */
		background: #fff;
		padding: var(--space-2);
	}
</style>
