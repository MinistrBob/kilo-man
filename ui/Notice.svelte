<script lang="ts">
	// Заметная панель (запись 007, раздел 4): карточка с полосой 4px слева цветом тона — то, на что владелец
	// смотрит в первую очередь: «Вопрос владельцу» (warning), «Решение по исключению» и заглушки (info).
	// С id — раздел карточки задачи <section id>, куда ведёт оглавление.
	import type { Snippet } from 'svelte'
	import type { Tone } from './tones'

	let { tone, title = '', id = '', children }: { tone: Tone; title?: string; id?: string; children?: Snippet } = $props()

	const anchor = $derived(id || undefined)
</script>

<svelte:element this={anchor ? 'section' : 'div'} class="card notice notice--{tone}" id={anchor}>
	{#if title}
		<h2>{title}</h2>
	{/if}
	{@render children?.()}
</svelte:element>
