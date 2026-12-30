<script lang="ts">
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { onMount, tick } from 'svelte';
	import AuthSheet from '#components/auth/AuthSheet.svelte';
	import OAuthButtons from '#components/auth/OAuthButtons.svelte';
	import TOTPChallenge from '#components/auth/TOTPChallenge.svelte';
	import TOTPSettings from '#components/auth/TOTPSettings.svelte';
	import { auth } from '#lib/stores/auth.ts';
	import { safeReturnPath } from '#lib/auth/stepUpApi.ts';
	import { userProfile } from '#lib/stores/user.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { MmTextField } from '@marmotdata/elements/text-field.js';

	// The page is public, so it shows no hostname, version or build details: those help an attacker

	interface LoginResponse {
		access_token?: string;
		requires_password_change?: boolean;
		requires_totp?: boolean;
		requires_totp_enrollment?: boolean;
		mfa_token?: string;
	}

	interface PendingConsent {
		// Sent back with Allow so the server approves this request and not one started since
		request_id: string;
		redirect_uri: string;
		client_id: string;
		client_name?: string;
		scopes: string[];
		scope_descriptions?: { scope: string; summary: string }[];
	}

	// Known scopes get translated copy; anything else falls back to the server's own description
	const scopeCopy: Record<string, () => string> = { openid: () => m.login_consent_scope_openid() };

	let username = $state('');
	let password = $state('');
	let newPassword = $state('');
	let confirmPassword = $state('');
	let error = $state('');
	let loading = $state(false);
	let showPasswordChangeForm = $state(false);
	let loginData: LoginResponse | null = $state(null);
	let pendingConsent = $state<PendingConsent | null>(null);
	let denied = $state(false);
	// The registered name is a claim the app makes about itself, so the id stays on screen beside it
	const consentClient = $derived(pendingConsent?.client_name || pendingConsent?.client_id || '');
	let usernameInput = $state<MmTextField>();
	let newPasswordInput = $state<MmTextField>();

	// Nobody can administer this Marmot yet. Where single sign-on lets people in all the same, they come here and not to the setup page
	let notSetUp = $state(false);
	// The form shows once it is known what stands above it, or after a moment, so that it doesn't move while someone types. A later answer takes the line below the form
	const PATIENCE = 600;
	let settled = $state(false);
	let answeredLate = $state(false);
	let buttonsKnown: () => void = () => {};
	const buttons = new Promise<void>((done) => (buttonsKnown = done));

	// The OAuth callback sends people here with ?error when the identity provider sign-in failed; the text is fixed so the URL cannot put words on the page
	const ssoFailed = page.url.searchParams.has('error');

	onMount(async () => {
		const settling = Promise.race([
			Promise.all([checkSetup(), buttons]),
			new Promise((done) => setTimeout(done, PATIENCE))
		]).then(() => (settled = true));
		if (page.url.searchParams.has('oauth_pending')) {
			await loadPendingConsent();
		}
		if (!pendingConsent) {
			await settling;
			await customElements.whenDefined('mm-text-field');
			await tick();
			usernameInput?.focus();
		}
	});

	async function checkSetup() {
		try {
			const response = await fetch('/api/v1/ui/config');
			const answer = response.ok ? await response.json() : {};
			// Reached with a token from an earlier Marmot, which was cleared on the way
			if (answer.setup_page === 'open')
				return goto(resolve(ssoFailed ? '/setup?error' : '/setup'), { replaceState: true });
			const missing = !!answer.admin_missing;
			answeredLate = settled;
			notSetUp = missing;
		} catch {
			// The form stands without it
		}
	}

	async function loadPendingConsent() {
		const token = auth.getToken();
		if (!token) return;
		// A stale token (expired, signing key rotated, server restarted) would show the consent screen and then fail at /oauth/authorize/complete with 401, so check it first
		try {
			const meRes = await fetch('/api/v1/users/me', {
				headers: { Authorization: `Bearer ${token}` }
			});
			if (!meRes.ok) {
				auth.clearToken();
				return;
			}
		} catch {
			return;
		}
		await fetchPendingConsent();
		if (pendingConsent) userProfile.load();
	}

	async function fetchPendingConsent() {
		try {
			const response = await fetch('/oauth/authorize/pending', { credentials: 'same-origin' });
			pendingConsent = response.ok ? await response.json() : null;
		} catch {
			// The fetch failed, so there is no request to show and the sign-in screen stays
			pendingConsent = null;
		}
	}

	async function handleConsentAllow() {
		error = '';
		loading = true;
		try {
			const token = auth.getToken();
			const response = await fetch('/oauth/authorize/complete', {
				method: 'POST',
				headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
				credentials: 'same-origin',
				body: JSON.stringify({ request_id: pendingConsent?.request_id ?? '' })
			});
			// Another sign-in started in this browser since the screen loaded, so show that request instead of approving it unseen
			if (response.status === 409) {
				await fetchPendingConsent();
				if (!pendingConsent) throw new Error(m.login_error_complete_authorization());
				error = m.login_consent_changed();
				loading = false;
				return;
			}
			if (!response.ok) throw new Error(m.login_error_complete_authorization());
			const data = await response.json();
			if (data.oauth_redirect) {
				window.location.href = data.oauth_redirect;
				return;
			}
			throw new Error(m.login_error_no_redirect());
		} catch (err) {
			error = err instanceof Error ? err.message : m.login_error_authorization_failed();
			loading = false;
		}
	}

	async function handleConsentCancel() {
		try {
			await fetch('/oauth/authorize/cancel', { method: 'POST', credentials: 'same-origin' });
		} catch {
			/* best-effort cancel */
		}
		denied = true;
	}

	// Full document navigation so the account language preference in the token applies from the first render; only in-app pages are accepted, with the same check as the step-up return path, so no spelling of the parameter can leave Marmot
	function finishSignIn(token: string) {
		auth.setToken(token);
		const redirectParam = page.url.searchParams.get('redirect');
		const redirectTo = safeReturnPath(redirectParam) ? redirectParam : '/';
		window.location.assign(resolve(redirectTo as '/'));
	}

	// Both a normal sign-in and a forced password change end here, so an OAuth client waiting for consent is asked either way rather than skipped after a password change
	async function completeSignIn(token: string) {
		if (page.url.searchParams.has('oauth_pending')) {
			auth.setToken(token);
			await loadPendingConsent();
			if (pendingConsent) return;
		}
		finishSignIn(token);
	}

	async function handleSubmit(e?: Event) {
		e?.preventDefault();
		if (loading) return;
		error = '';
		loading = true;
		try {
			const response = await fetch('/api/v1/users/login', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ username, password })
			});
			if (!response.ok)
				throw new Error(
					response.status === 429 ? m.step_up_too_many() : m.login_error_invalid_credentials()
				);
			await proceed(await response.json());
		} catch (err) {
			error = err instanceof Error ? err.message : m.login_error_login_failed();
		} finally {
			loading = false;
		}
	}

	// Sign-in, the forced password change and the TOTP steps each answer with the next step the server requires
	async function proceed(data: LoginResponse) {
		loginData = data;
		if (data.requires_totp || data.requires_totp_enrollment) {
			password = '';
			showPasswordChangeForm = false;
			return;
		}
		if (data.requires_password_change) {
			showPasswordChangeForm = true;
			await tick();
			newPasswordInput?.focus();
			return;
		}
		if (!data.access_token) throw new Error(m.login_error_no_token());
		await completeSignIn(data.access_token);
	}

	async function verifyTOTP(code: string) {
		if (loading) return;
		loading = true;
		error = '';
		try {
			const response = await fetch('/api/v1/users/login/totp', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ mfa_token: loginData?.mfa_token, code })
			});
			if (!response.ok)
				throw new Error(response.status === 429 ? m.totp_rate_limited() : m.totp_invalid_code());
			await proceed(await response.json());
		} catch (err) {
			error = err instanceof Error ? err.message : m.totp_error();
		} finally {
			loading = false;
		}
	}

	async function handlePasswordChange(e?: Event) {
		e?.preventDefault();
		if (loading) return;
		error = '';
		if (newPassword !== confirmPassword) {
			error = m.login_error_password_mismatch();
			return;
		}
		if (newPassword.length < 8) {
			error = m.login_error_password_too_short();
			return;
		}
		loading = true;
		try {
			// With two-factor on, the change happens mid sign-in and is authorised by the MFA token instead of a session
			const response = await fetch(
				loginData?.mfa_token ? '/api/v1/users/login/password' : '/api/v1/users/update-password',
				{
					method: 'POST',
					headers: {
						'Content-Type': 'application/json',
						Authorization: `Bearer ${loginData?.access_token ?? ''}`
					},
					body: JSON.stringify({ new_password: newPassword, mfa_token: loginData?.mfa_token })
				}
			);
			if (!response.ok) throw new Error(m.login_error_update_password());
			await proceed(await response.json());
		} catch (err) {
			error = err instanceof Error ? err.message : m.login_error_password_change_failed();
		} finally {
			loading = false;
		}
	}

	async function goBackToLogin() {
		showPasswordChangeForm = false;
		loginData = null;
		newPassword = '';
		confirmPassword = '';
		error = '';
		await tick();
		usernameInput?.focus();
	}

	function valueOf(e: Event): string {
		return (e.target as HTMLInputElement).value;
	}
</script>

<AuthSheet>
	{#if pendingConsent && denied}
		<mm-heading level={1} variant="display-title">{m.login_denied_heading()}</mm-heading>
		<mm-text variant="body" tone="secondary" block>
			{m.login_denied_body({ client: consentClient })}
		</mm-text>
		<mm-button href={resolve('/')} icon="home">{m.login_go_home()}</mm-button>
	{:else if pendingConsent}
		<mm-heading level={1} variant="display-title">{m.login_authorize_heading()}</mm-heading>
		<mm-text variant="body" block>{m.login_consent_asking({ client: consentClient })}</mm-text>
		{#if $userProfile}
			<mm-owner-chip
				name={$userProfile.name || $userProfile.username}
				email={$userProfile.email ?? ''}
				avatar-size={24}
			></mm-owner-chip>
		{/if}
		{#if error}
			<mm-callout tone="danger" compact urgent>{error}</mm-callout>
		{/if}
		{#if pendingConsent.scope_descriptions?.length}
			<div class="mm-stack" style="--mm-gap: var(--space-2)">
				<mm-text variant="label" block>{m.login_consent_can({ client: consentClient })}</mm-text>
				<mm-list dense style="--mm-list-inset: 0">
					{#each pendingConsent.scope_descriptions as d (d.scope)}
						<mm-list-item>
							<mm-icon slot="start" name="account-circle"></mm-icon>{scopeCopy[d.scope]?.() ??
								d.summary}
						</mm-list-item>
					{/each}
				</mm-list>
			</div>
		{/if}
		<mm-description-list layout="stacked">
			<mm-description term={m.login_consent_client()} mono>
				{pendingConsent.client_id}
			</mm-description>
			<mm-description term={m.login_consent_returns_to()} mono>
				{pendingConsent.redirect_uri}
			</mm-description>
		</mm-description-list>
		<!-- design-check-allow button-caption: the person needs this to decide whether to allow access -->
		<mm-text variant="caption" tone="secondary" block>
			{m.login_consent_warning({ command: 'marmot login' })}
		</mm-text>
		<div class="mm-cluster" style="--mm-gap: var(--space-3)">
			<mm-button disabled={loading} onclick={handleConsentCancel}>
				{m.login_deny_button()}
			</mm-button>
			<mm-button variant="primary" {loading} onclick={handleConsentAllow}>
				{m.login_authorize_button()}
			</mm-button>
		</div>
		<!-- design-check-allow button-caption: says how to undo the choice above -->
		<mm-text variant="caption" tone="secondary" block>{m.login_consent_revoke_hint()}</mm-text>
	{:else if loginData?.requires_totp}
		<mm-heading level={1} variant="display-title">{m.totp_title()}</mm-heading>
		<mm-text variant="body" tone="secondary" block>{m.totp_login_help()}</mm-text>
		{#if error}
			<mm-callout tone="danger" compact urgent>{error}</mm-callout>
		{/if}
		<TOTPChallenge verify={verifyTOTP} {loading} />
		<mm-button variant="ghost" icon="arrow-back" onclick={goBackToLogin}>
			{m.login_back_to_login_button()}
		</mm-button>
	{:else if loginData?.requires_totp_enrollment}
		<mm-heading level={1} variant="display-title">{m.totp_enrollment_title()}</mm-heading>
		<mm-text variant="body" tone="secondary" block>{m.totp_enrollment_help()}</mm-text>
		<TOTPSettings
			enrollmentToken={loginData.mfa_token}
			onEnrolled={() => void completeSignIn(auth.getToken() || '')}
		/>
		<mm-button variant="ghost" icon="arrow-back" onclick={goBackToLogin}>
			{m.login_back_to_login_button()}
		</mm-button>
	{:else if showPasswordChangeForm}
		<mm-heading level={1} variant="display-title">{m.login_change_password_heading()}</mm-heading>
		<mm-text variant="body" tone="secondary" block>{m.login_change_password_hint()}</mm-text>
		<form class="mm-stack fields" onsubmit={handlePasswordChange}>
			{#if error}
				<mm-callout tone="danger" compact urgent>{error}</mm-callout>
			{/if}
			<mm-text-field
				bind:this={newPasswordInput}
				name="new-password"
				type="password"
				label={m.login_new_password_label()}
				autocomplete="new-password"
				help={m.login_new_password_help()}
				value={newPassword}
				required
				oninput={(e: Event) => (newPassword = valueOf(e))}
			></mm-text-field>
			<mm-text-field
				name="confirm-password"
				type="password"
				label={m.login_confirm_password_label()}
				autocomplete="new-password"
				value={confirmPassword}
				required
				oninput={(e: Event) => (confirmPassword = valueOf(e))}
			></mm-text-field>
			<mm-button class="block" variant="primary" type="submit" {loading}>
				{m.login_change_password_button()}
			</mm-button>
		</form>
		<mm-button variant="ghost" icon="arrow-back" onclick={goBackToLogin}>
			{m.login_back_to_login_button()}
		</mm-button>
	{:else}
		<div class="mm-stack signin" class:settled>
			<mm-heading level={1} variant="display-title">{m.login_signin_heading()}</mm-heading>
			{#if ssoFailed}
				<mm-callout tone="danger" heading={m.login_sso_failed_heading()}>
					{m.login_sso_failed_body()}
				</mm-callout>
			{/if}
			<OAuthButtons onready={buttonsKnown} />
			{#if notSetUp && !answeredLate}
				<mm-callout tone="info" heading={m.login_not_set_up_heading()}>
					{m.login_not_set_up_body()}
					<mm-button slot="actions" size="sm" href={resolve('/setup')}>
						{m.login_not_set_up_button()}
					</mm-button>
				</mm-callout>
			{/if}
			<form class="mm-stack fields" onsubmit={handleSubmit}>
				{#if error}
					<mm-callout tone="danger" compact urgent>{error}</mm-callout>
				{/if}
				<mm-text-field
					bind:this={usernameInput}
					name="username"
					label={m.login_username_label()}
					autocomplete="username"
					value={username}
					required
					oninput={(e: Event) => (username = valueOf(e))}
				></mm-text-field>
				<mm-text-field
					name="password"
					type="password"
					label={m.login_password_label()}
					autocomplete="current-password"
					value={password}
					required
					oninput={(e: Event) => (password = valueOf(e))}
				></mm-text-field>
				<mm-button class="block" variant="primary" type="submit" {loading}>
					{m.login_signin_button()}
				</mm-button>
			</form>
			{#if !notSetUp}
				<mm-text variant="caption" tone="secondary" block>{m.login_forgotten_password()}</mm-text>
			{:else if answeredLate}
				<mm-text variant="caption" tone="secondary" block>
					{m.login_not_set_up_heading()}.
					<mm-link href={resolve('/setup')}>{m.login_not_set_up_button()}</mm-link>
				</mm-text>
			{/if}
		</div>
	{/if}
</AuthSheet>

<style>
	.signin {
		--mm-gap: var(--space-5);
	}
	.signin:not(.settled) {
		visibility: hidden;
	}
	.fields {
		--mm-gap: var(--space-4);
	}
	.block {
		display: flex;
	}
</style>
