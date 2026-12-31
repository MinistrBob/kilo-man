<script lang="ts">
	// Карточка (запись 007, раздел 4): поверхность с рамкой, скруглением и заголовком h2 внутри. С id —
	// раздел карточки задачи <section id>: якорь, куда ведёт оглавление фрагментом #…; без id — <div>
	// (сводка задачи без заголовка).
	import type { Snippet } from 'svelte'

	let { title = '', id = '', children }: { title?: string; id?: string; children?: Snippet } = $props()

	const anchor = $derived(id || undefined)
</script>

<svelte:element this={anchor ? 'section' : 'div'} class="card" id={anchor}>
	{#if title}
		<h2>{title}</h2>
	{/if}
	{@render children?.()}
</svelte:element>
