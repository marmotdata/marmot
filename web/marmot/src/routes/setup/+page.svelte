<script lang="ts">
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import AuthSheet from '#components/auth/AuthSheet.svelte';
	import TOTPSettings from '#components/auth/TOTPSettings.svelte';
	import { auth } from '#lib/stores/auth.ts';
	import { m } from '#lib/paraglide/messages.js';
	import type { MmTextField } from '@marmotdata/elements/text-field.js';

	// Where the link from `marmot setup-link` leads. The code is in the fragment, which stays in the browser, and pasting a new link into the same tab changes only that
	const code = $derived(page.url.hash.slice(1));
	let endedCode = $state('');
	const hasLink = $derived(!!code && code !== endedCode);

	let command = $state('');
	let loading = $state(true);
	let password = $state('');
	let error = $state('');
	let saving = $state(false);
	let taken = $state(false);
	let enrollmentToken = $state('');
	let field = $state<MmTextField>();

	onMount(async () => {
		try {
			const response = await fetch('/api/v1/ui/config');
			if (response.ok) command = (await response.json()).setup_command ?? '';
			// Set up already, or a Marmot that needs no link
			if (response.ok && !command) return leave('/login');
		} catch {
			// Setting the password says what is wrong
		}
		loading = false;
	});

	$effect(() => {
		if (field) void customElements.whenDefined('mm-text-field').then(() => field?.focus());
	});

	// Replaces this page, so Back does not lead to a link that has been used
	function leave(to: '/' | '/login') {
		window.location.replace(resolve(to));
	}

	async function handleSubmit(e: SubmitEvent) {
		e.preventDefault();
		if (saving) return;
		error = '';
		if ([...password].length < 8) {
			error = m.setup_password_short();
			return;
		}
		if (new TextEncoder().encode(password).length > 72) {
			error = m.setup_password_long();
			return;
		}
		saving = true;
		const used = code;
		try {
			const response = await fetch('/api/v1/users/setup', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ code: used, new_password: password })
			});
			if (response.status === 404) {
				taken = true;
				return;
			}
			if (response.status === 410) {
				endedCode = used;
				return;
			}
			if (response.status === 429) {
				error = m.setup_rate_limited();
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
		} catch {
			error = m.setup_error();
		} finally {
			saving = false;
		}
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
	{:else if loading}
		<mm-loading label={m.setup_title()}></mm-loading>
	{:else if hasLink}
		<mm-heading level={1} variant="display-title">{m.setup_heading()}</mm-heading>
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
				help={m.login_new_password_help()}
				value={password}
				oninput={(e: Event) => (password = (e.target as HTMLInputElement).value)}
			></mm-text-field>
			<mm-button class="block" variant="primary" type="submit" disabled={saving}>
				{m.setup_button()}
			</mm-button>
		</form>
	{:else}
		<mm-heading level={1} variant="display-title">{m.setup_link_heading()}</mm-heading>
		{#if code}
			<mm-callout tone="warning" compact urgent>{m.setup_link_ended()}</mm-callout>
		{/if}
		<mm-text variant="body" tone="secondary" block>{m.setup_link_body()}</mm-text>
		<mm-code-sample wrap language="text" label={m.setup_command_label()} code={command}
		></mm-code-sample>
	{/if}
</AuthSheet>

<style>
	.fields {
		--mm-gap: var(--space-4);
	}
	.block {
		display: flex;
	}
</style>
