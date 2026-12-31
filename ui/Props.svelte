<script lang="ts">
	// Список свойств (запись 007, раздел 4): сетка «метка — значение» — метка вторичным цветом, значение
	// обычным; в узком окне — одна колонка. Пары dt/dd пишет страница; SHA и версии — code.sha
	// моноширинным с переносом.
	import type { Snippet } from 'svelte'

	let { children }: { children?: Snippet } = $props()
</script>

<dl class="props">
	{@render children?.()}
</dl>
