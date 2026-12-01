<script lang="ts">
	import { fetchApi } from '#lib/api.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { m } from '#lib/paraglide/messages.js';

	let currentPassword = $state('');
	let newPassword = $state('');
	let confirmPassword = $state('');
	let busy = $state(false);
	let error = $state('');
	let currentError = $state('');

	// The server hashes with bcrypt, which takes at most 72 bytes
	const validLength = $derived(
		newPassword.length >= 8 && new TextEncoder().encode(newPassword).length <= 72
	);
	const mismatch = $derived(!!confirmPassword && newPassword !== confirmPassword);
	const canSubmit = $derived(!!currentPassword && validLength && !!confirmPassword && !mismatch);

	const valueOf = (e: Event) => (e.target as HTMLInputElement).value;

	async function changePassword(e: Event) {
		e.preventDefault();
		if (!canSubmit || busy) return;
		error = currentError = '';
		busy = true;
		try {
			const response = await fetchApi('/users/update-password', {
				method: 'POST',
				body: JSON.stringify({ current_password: currentPassword, new_password: newPassword })
			});
			if (response.ok) {
				auth.setToken((await response.json()).access_token);
				currentPassword = newPassword = confirmPassword = '';
				toasts.success(m.password_saved());
				return;
			}
			const body: { fields?: { field: string }[] } = await response.json();
			if (body.fields?.some((f) => f.field === 'current_password'))
				currentError = m.password_wrong_current();
			else error = m.password_error();
		} catch {
			error = m.password_error();
		} finally {
			busy = false;
		}
	}
</script>

<mm-section heading={m.password_heading()} description={m.password_description()}>
	<form class="mm-stack fields" onsubmit={changePassword}>
		{#if error}<mm-callout tone="danger" compact urgent>{error}</mm-callout>{/if}
		<mm-text-field
			label={m.password_current_label()}
			type="password"
			autocomplete="current-password"
			value={currentPassword}
			error={currentError}
			required
			oninput={(e: Event) => {
				currentPassword = valueOf(e);
				currentError = '';
			}}
		></mm-text-field>
		<mm-text-field
			label={m.login_new_password_label()}
			type="password"
			autocomplete="new-password"
			minlength={8}
			help={m.login_new_password_help()}
			value={newPassword}
			required
			oninput={(e: Event) => (newPassword = valueOf(e))}
		></mm-text-field>
		<mm-text-field
			label={m.login_confirm_password_label()}
			type="password"
			autocomplete="new-password"
			value={confirmPassword}
			error={mismatch ? m.login_error_password_mismatch() : ''}
			required
			oninput={(e: Event) => (confirmPassword = valueOf(e))}
		></mm-text-field>
		<div>
			<mm-button variant="primary" type="submit" loading={busy} disabled={!canSubmit}
				>{m.password_heading()}</mm-button
			>
		</div>
	</form>
</mm-section>

<style>
	.fields {
		--mm-gap: var(--space-4);
		max-width: 32rem;
	}
</style>
