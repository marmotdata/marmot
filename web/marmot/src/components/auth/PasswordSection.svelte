<script lang="ts">
	import { tick } from 'svelte';
	import { fetchApi } from '#lib/api.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { confirmIdentity, ensureRecentSignIn } from '#lib/auth/stepUp.ts';
	import { auth } from '#lib/stores/auth.ts';
	import UnlinksChatNote from '#components/chat/UnlinksChatNote.svelte';
	import { toasts } from '#lib/stores/toast.ts';

	let editing = $state(false);
	let next = $state('');
	let nextError = $state('');
	let starting = $state(false);
	let saving = $state(false);
	let field = $state<HTMLElement>();

	const long = $derived(next.length >= 8);

	const purpose = { kind: 'password' };

	// Changing the password needs a recent sign-in, so an older one is confirmed first in a small window, straight from the click so the browser lets it open
	async function start() {
		if (starting) return;
		starting = true;
		try {
			if (await ensureRecentSignIn(purpose)) {
				editing = true;
				await tick();
				field?.focus();
			}
		} catch {
			toasts.error(m.account_password_error());
		} finally {
			starting = false;
		}
	}

	function cancel() {
		editing = false;
		next = '';
		nextError = '';
	}

	// The server answers a missing current password when the sign-in has aged out while the person was typing, so confirm it's them once and send it again
	async function save(mayConfirm: boolean): Promise<void> {
		const response = await fetchApi('/users/update-password', {
			method: 'POST',
			body: JSON.stringify({ new_password: next })
		});
		if (response.ok) {
			// Changing the password signs every other session out, so the token it returns replaces this one
			const data: { access_token?: string } = await response.json();
			if (data.access_token) auth.setToken(data.access_token);
			cancel();
			toasts.success(m.account_password_changed());
			return;
		}
		const body: { fields?: { field: string }[] } = await response.json().catch(() => ({}));
		const fields = body.fields ?? [];
		if (fields.some((f) => f.field === 'current_password') && mayConfirm) {
			if (await confirmIdentity(purpose)) return save(false);
			return;
		}
		nextError = fields.some((f) => f.field === 'new_password')
			? m.login_error_password_too_short()
			: m.account_password_error();
	}

	async function submit(e: Event) {
		e.preventDefault();
		if (saving) return;
		nextError = '';
		if (!long) {
			nextError = m.login_error_password_too_short();
			return;
		}
		saving = true;
		try {
			await save(true);
		} catch {
			nextError = m.account_password_error();
		} finally {
			saving = false;
		}
	}
</script>

<mm-section heading={m.account_password()} description={m.account_password_intro()}>
	{#if !editing}
		<mm-button slot="actions" variant="secondary" loading={starting} onclick={start}>
			{m.login_change_password_button()}
		</mm-button>
	{:else}
		<form class="mm-stack fields" onsubmit={submit}>
			<mm-text-field
				bind:this={field}
				name="new-password"
				type="password"
				label={m.login_new_password_label()}
				autocomplete="new-password"
				help={m.login_new_password_help()}
				value={next}
				error={nextError}
				oninput={(e: Event) => {
					next = (e.target as HTMLInputElement).value;
					nextError = '';
				}}
			></mm-text-field>
			<UnlinksChatNote />
			<div class="actions">
				<mm-button type="submit" variant="secondary" loading={saving} disabled={!long || saving}>
					{m.common_save()}
				</mm-button>
				<mm-button type="button" variant="ghost" onclick={cancel}>{m.common_cancel()}</mm-button>
			</div>
		</form>
	{/if}
</mm-section>

<style>
	.fields {
		--mm-gap: var(--space-4);
		max-width: 32rem;
	}
	.actions {
		display: flex;
		gap: var(--space-2);
	}
</style>
