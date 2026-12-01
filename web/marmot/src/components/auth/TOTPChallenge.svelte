<script lang="ts">
	import { m } from '#lib/paraglide/messages.js';
	import type { MmTextField } from '@marmotdata/elements/text-field.js';

	let {
		verify,
		loading = false
	}: {
		verify: (code: string) => Promise<void>;
		loading?: boolean;
	} = $props();

	let digits = $state<string[]>(Array(6).fill(''));
	let recoveryMode = $state(false);
	let recoveryCode = $state('');
	let submitting = $state(false);
	let inputs: HTMLInputElement[] = [];
	let recoveryInput = $state<MmTextField>();

	// The sign-in form is still busy when this mounts, so focus waits until the inputs are enabled
	$effect(() => {
		if (!loading && !submitting && !recoveryMode) inputs[0]?.focus();
	});

	async function submit(code: string) {
		if (loading || submitting) return;
		submitting = true;
		try {
			await verify(code);
		} finally {
			submitting = false;
			digits = Array(6).fill('');
			recoveryCode = '';
			if (recoveryMode) recoveryInput?.focus();
			else inputs[0]?.focus();
		}
	}

	function fill(index: number, raw: string) {
		const value = raw.replace(/\D/g, '');
		const start = value.length === 6 ? 0 : index;
		const next = [...digits];
		const added = value.slice(0, 6 - start).split('');
		if (added.length) added.forEach((digit, offset) => (next[start + offset] = digit));
		else next[index] = '';
		digits = next;
		if (next.every(Boolean)) void submit(next.join(''));
		else if (added.length) inputs[Math.min(start + added.length, 5)]?.focus();
	}

	function paste(event: ClipboardEvent) {
		const value = event.clipboardData?.getData('text').replace(/[\s-]/g, '') ?? '';
		if (/^\d{6}$/.test(value)) {
			event.preventDefault();
			digits = value.split('');
			void submit(value);
		} else if (/^[a-f\d]{32}$/i.test(value)) {
			event.preventDefault();
			recoveryMode = true;
			recoveryCode = value;
			void submit(value);
		}
	}

	function keydown(index: number, event: KeyboardEvent) {
		if (event.key === 'Backspace' && !digits[index] && index > 0) {
			event.preventDefault();
			digits = digits.map((digit, position) => (position === index - 1 ? '' : digit));
			inputs[index - 1]?.focus();
		} else if (event.key === 'ArrowLeft') inputs[Math.max(index - 1, 0)]?.focus();
		else if (event.key === 'ArrowRight') inputs[Math.min(index + 1, 5)]?.focus();
	}

	function toggleMode() {
		recoveryMode = !recoveryMode;
		setTimeout(() => (recoveryMode ? recoveryInput : inputs[0])?.focus(), 0);
	}
</script>

<div class="mm-stack challenge">
	{#if recoveryMode}
		<form
			class="mm-stack"
			onsubmit={(event) => {
				event.preventDefault();
				if (recoveryCode.trim()) void submit(recoveryCode.trim());
			}}
		>
			<mm-text-field
				bind:this={recoveryInput}
				label={m.totp_code()}
				value={recoveryCode}
				autocomplete="one-time-code"
				maxlength={128}
				mono
				required
				oninput={(event: Event) => (recoveryCode = (event.target as HTMLInputElement).value)}
				onpaste={(event: ClipboardEvent) => {
					const value = event.clipboardData?.getData('text').trim() ?? '';
					if (/^[a-f\d]{32}$/i.test(value)) {
						event.preventDefault();
						recoveryCode = value;
						void submit(value);
					}
				}}
			></mm-text-field>
			<mm-button class="block" variant="primary" type="submit" {loading}
				>{m.totp_verify()}</mm-button
			>
		</form>
	{:else}
		<div role="group" aria-label={m.totp_code()} class="digits">
			{#each [0, 1, 2, 3, 4, 5] as index (index)}
				<input
					bind:this={inputs[index]}
					class="digit"
					value={digits[index]}
					aria-label={m.totp_digit_label({ number: String(index + 1) })}
					type="text"
					inputmode="numeric"
					autocomplete={index === 0 ? 'one-time-code' : 'off'}
					maxlength="6"
					disabled={loading || submitting}
					oninput={(event) => fill(index, event.currentTarget.value)}
					onpaste={paste}
					onkeydown={(event) => keydown(index, event)}
					onfocus={(event) => event.currentTarget.select()}
				/>
			{/each}
		</div>
	{/if}
	{#if loading || submitting}<mm-text variant="caption" tone="secondary" block role="status"
			>{m.totp_verifying()}</mm-text
		>{/if}
	<mm-button variant="ghost" onclick={toggleMode}>
		{recoveryMode ? m.totp_use_authenticator() : m.totp_use_recovery()}
	</mm-button>
</div>

<style>
	.challenge {
		--mm-gap: var(--space-4);
		justify-items: start;
	}
	.digits {
		display: flex;
		gap: var(--space-2);
	}
	/* Drawn as mm-text-field draws its box, which has no one-character-per-box variant */
	.digit {
		border: 1px solid var(--mm-control-border);
		border-radius: var(--radius-sm);
		background: var(--mm-surface);
		color: var(--mm-text);
		font-family: var(--font-mono);
		text-align: center;
		transition: border-color var(--mm-dur-press) var(--mm-ease);
	}
	.digit:hover {
		border-color: var(--mm-text-2);
	}
	.digit:focus {
		border-color: var(--mm-text);
		outline: none;
	}
	.digit:focus-visible {
		box-shadow: inset 0 0 0 1px var(--mm-text);
	}
	.digit:disabled {
		background: var(--mm-sunken);
	}
	.digit {
		inline-size: 2.75rem;
		block-size: 3.25rem;
		font: var(--text-heading);
	}
	.block {
		display: flex;
	}
</style>
