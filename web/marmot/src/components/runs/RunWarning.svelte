<script lang="ts">
	// A run's warning, with the commands it quotes shown as such.
	let { text }: { text: string } = $props();
</script>

{#each text.split('`') as part, i (i)}{#if i % 2}<code>{part}</code>{:else}{part}{/if}{/each}
