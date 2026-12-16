<script lang="ts">
	let { bad = false }: { bad?: boolean } = $props();
</script>

<span style="color: {bad ? 'var(--mm-danger)' : 'var(--mm-text-2)'}"></span>
<span style:background="var(--mm-primary)"></span>
