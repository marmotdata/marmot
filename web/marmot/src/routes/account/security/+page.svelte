<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import PasswordSettings from '#components/auth/PasswordSettings.svelte';
	import TOTPSettings from '#components/auth/TOTPSettings.svelte';
	import { userProfile } from '#lib/stores/user.ts';
	import { m } from '#lib/paraglide/messages.js';

	// Single sign-on accounts have no password or second factor of their own here
	onMount(async () => {
		const profile = await userProfile.load();
		if (profile?.identities?.length) goto(resolve('/account'), { replaceState: true });
	});
</script>

<svelte:head>
	<title>{m.settings_group_security()} · {m.account_title()}</title>
</svelte:head>

{#if $userProfile && !$userProfile.identities?.length}
	<PasswordSettings />
	<TOTPSettings />
{/if}
