<script lang="ts">
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import AuthSheet from '#components/auth/AuthSheet.svelte';
	import OAuthButtons from '#components/auth/OAuthButtons.svelte';
	import TOTPSettings from '#components/auth/TOTPSettings.svelte';
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { MmTextField } from '@marmotdata/elements/text-field.js';

	// Where a new Marmot opens, and where the link from `marmot setup-link` leads. The code is in the fragment, which stays in the browser, and pasting a new link into the same tab changes only that
	const code = $derived(page.url.hash.slice(1));
	let endedCode = $state('');
	const hasLink = $derived(!!code && code !== endedCode);

	let command = $state('');
	// open lets the first visitor choose the password without a link. Anything else is why a link is needed, if there is something to say
	let setupPage = $state('');
	let loading = $state(true);
	const ssoFailed = page.url.searchParams.has('error');
	// The form shows once it is known which other ways in stand below it, so that it does not move, or after this many milliseconds
	const PATIENCE = 600;
	let settled = $state(false);
	let password = $state('');
	let error = $state('');
	let refused = $state('');
	let refusals = $state(0);
	let saving = $state(false);
	let taken = $state(false);
	let otherAdmin = $state(false);
	// Where colleagues sign in another way, one who comes here first must not take this password for their own
	let sso = $state(false);
	let enrollmentToken = $state('');
	let field = $state<MmTextField>();

	onMount(async () => {
		try {
			const response = await fetch('/api/v1/ui/config');
			const answer = response.ok ? await response.json() : {};
			command = answer.setup_command ?? '';
			setupPage = answer.setup_page ?? '';
			// Set up already, or a Marmot that needs no link
			if (response.ok && !command) return leave('/login');
		} catch {
			// Setting the password says what is wrong
		}
		loading = false;
		setTimeout(() => (settled = true), PATIENCE);
	});

	$effect(() => {
		if (field && settled)
			void customElements.whenDefined('mm-text-field').then(() => field?.focus());
	});

	// Replaces this page, so Back does not lead to a link that has been used
	function leave(to: '/' | '/login') {
		window.location.replace(resolve(to));
	}

	async function handleSubmit(e: SubmitEvent) {
		e.preventDefault();
		if (saving) return;
		error = refused = '';
		if ([...password].length < 8) {
			refused = m.setup_password_short();
			refusals++;
			return;
		}
		if (new TextEncoder().encode(password).length > 72) {
			refused = m.setup_password_long();
			refusals++;
			return;
		}
		saving = true;
		try {
			await setPassword(hasLink ? code : '');
		} catch {
			error = m.setup_error();
		} finally {
			saving = false;
		}
	}

	async function setPassword(used: string): Promise<void> {
		const response = await fetch('/api/v1/users/setup', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ code: used || undefined, new_password: password })
		});
		if (response.status === 404) {
			taken = true;
			return;
		}
		if (response.status === 409) {
			otherAdmin = true;
			return;
		}
		if (response.status === 410 && used) {
			endedCode = used;
			// Whoever comes first needs no link, so one that has ended is no reason to stop
			if (setupPage === 'open') return setPassword('');
			return;
		}
		if (response.status === 410 || response.status === 403) {
			setupPage = response.status === 410 ? 'expired' : 'address';
			return;
		}
		if (!response.ok) throw new Error(`setup answered ${response.status}`);
		const answer = await response.json();
		if (answer.mfa_token) {
			enrollmentToken = answer.mfa_token;
			return;
		}
		auth.setToken(answer.access_token);
		leave('/');
	}
</script>

<svelte:head>
	<title>{m.setup_title()}</title>
</svelte:head>

<AuthSheet>
	{#if enrollmentToken}
		<mm-heading level={1} variant="display-title">{m.totp_enrollment_title()}</mm-heading>
		<mm-text variant="body" tone="secondary" block>{m.totp_enrollment_help()}</mm-text>
		<TOTPSettings {enrollmentToken} onEnrolled={() => leave('/')} />
	{:else if taken}
		<mm-heading level={1} variant="display-title">{m.setup_taken_heading()}</mm-heading>
		<mm-text variant="body" tone="secondary" block>{m.setup_taken_body()}</mm-text>
		<mm-button class="block" variant="primary" href={resolve('/login')}>
			{m.login_signin_button()}
		</mm-button>
	{:else if otherAdmin}
		<mm-heading level={1} variant="display-title">{m.setup_other_admin_heading()}</mm-heading>
		<mm-text variant="body" block>{m.setup_other_admin_body()}</mm-text>
		<OAuthButtons alone />
		<mm-text variant="body" tone="secondary" block>
			{m.setup_other_admin_command({ username: 'admin' })}
		</mm-text>
		{@render setupCommand()}
	{:else if loading}
		<mm-loading label={m.setup_title()}></mm-loading>
	{:else if hasLink || setupPage === 'open'}
		<div class="mm-stack choose" class:settled>
			<mm-heading level={1} variant="display-title">
				{sso ? m.setup_heading_admin() : m.setup_heading()}
			</mm-heading>
			{#if ssoFailed}
				<mm-callout tone="danger" compact>{m.login_sso_failed_heading()}</mm-callout>
			{/if}
			<mm-text variant="body" tone="secondary" block>
				{m.setup_username({ username: 'admin' })}
			</mm-text>
			<form class="mm-stack fields" onsubmit={handleSubmit}>
				{#if error}
					<mm-callout tone="danger" compact urgent>{error}</mm-callout>
				{/if}
				<!-- Tells password managers whose password this is, and is never shown -->
				<!-- eslint-disable-next-line svelte/no-restricted-html-elements -->
				<input type="text" name="username" autocomplete="username" value="admin" readonly hidden />
				<mm-text-field
					bind:this={field}
					name="new-password"
					type="password"
					label={m.login_password_label()}
					autocomplete="new-password"
					help={refused ? '' : m.login_new_password_help()}
					error={refused}
					value={password}
					oninput={(e: Event) => (password = (e.target as HTMLInputElement).value)}
				></mm-text-field>
				<!-- The field shows it but does not announce it. Drawn anew each time, so that pressing the button again says it again -->
				{#key refusals}
					<span class="sr-only" role="alert">{refused}</span>
				{/key}
				<mm-button class="block" variant="primary" type="submit" disabled={saving}>
					{m.setup_button()}
				</mm-button>
			</form>
			<OAuthButtons
				instead
				onready={(any) => {
					sso = any;
					settled = true;
				}}
			/>
		</div>
	{:else}
		<mm-heading level={1} variant="display-title">{m.setup_link_heading()}</mm-heading>
		{#if code}
			<mm-callout tone="warning" compact urgent>{m.setup_link_ended()}</mm-callout>
		{:else if setupPage === 'expired'}
			<mm-text variant="body" block>{m.setup_link_expired()}</mm-text>
		{:else if setupPage === 'address'}
			<mm-text variant="body" block>{m.setup_link_address()}</mm-text>
		{/if}
		<mm-text variant="body" tone="secondary" block>{m.setup_link_body()}</mm-text>
		{@render setupCommand()}
	{/if}
</AuthSheet>

{#snippet setupCommand()}
	<mm-code-sample wrap language="text" label={m.setup_command_label()} code={command}
	></mm-code-sample>
{/snippet}

<style>
	.choose {
		--mm-gap: var(--space-5);
	}
	.choose:not(.settled) {
		visibility: hidden;
	}
	.fields {
		--mm-gap: var(--space-4);
	}
	.block {
		display: flex;
	}
</style>
