<script lang="ts">
	import ChatAccounts from '#components/auth/ChatAccounts.svelte';
	import { m } from '#lib/paraglide/messages.js';
</script>

<svelte:head>
	<title>{m.account_chat()} · {m.account_title()}</title>
</svelte:head>

<ChatAccounts />
