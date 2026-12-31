<script lang="ts">
	// Хлебные крошки (запись 005, раздел 4; запись 008, раздел 9): первая строка рабочей области
	// карточки; каждое звено, кроме последнего, — ссылка, последнее — текст; звенья разделены « › ».
	// Крошки строит приложение из модели страницы — cardCrumbs в addresses.ts.
	import type { Crumb } from './addresses'

	let { crumbs }: { crumbs: Crumb[] } = $props()
</script>

{#if crumbs.length > 0}
	<nav aria-label="Хлебные крошки">
		<p>
			{#each crumbs as crumb, index (index)}
				{#if index > 0}<span class="separator" aria-hidden="true">{' › '}</span>{/if}
				{#if crumb.href}
					<a href={crumb.href}>{crumb.label}</a>
				{:else}
					<span class="current">{crumb.label}</span>
				{/if}
			{/each}
		</p>
	</nav>
{/if}
