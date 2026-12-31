<script lang="ts">
	// Пустое состояние (запись 007, раздел 4): блок с прежним текстом вместо таблицы или списка без
	// строк — на месте таблицы, а не строкой с colspan.
	import type { Snippet } from 'svelte'

	let { children }: { children?: Snippet } = $props()
</script>

<p class="empty">
	{@render children?.()}
</p>
