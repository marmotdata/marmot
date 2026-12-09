<script lang="ts">
	let { left = 0 }: { left?: number } = $props();
</script>

<span class="status" style="inset-inline-start: {left}%"></span>
