<script lang="ts">
	// Таблица (запись 007, раздел 4): заголовок на поверхности страницы, строки — сниппет children внутри
	// tbody; широкая таблица прокручивается в своём блоке (.scroll) в узком окне; наведение на строку — фон
	// --accent-soft. Линию состояния строка несёт классом line line--<тон> — его ставит страница.
	import type { Snippet } from 'svelte'

	let { head, children }: { head: readonly string[]; children?: Snippet } = $props()
</script>

<div class="scroll">
	<table>
		<thead>
			<tr>
				{#each head as title}
					<th scope="col">{title}</th>
				{/each}
			</tr>
		</thead>
		<tbody>
			{@render children?.()}
		</tbody>
	</table>
</div>
