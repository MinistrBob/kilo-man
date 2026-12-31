<script lang="ts">
	// Шапка страницы (запись 007, раздел 4): первая в рабочей области после крошек — заголовок h1 и строка
	// сведений под ним. Сведения — сниппет children: на списке — «пилюля» активной вехи, слоты и
	// переключатель порядка; на карточке — «пилюля» стадии с пометкой и причина ожидания.
	import type { Snippet } from 'svelte'

	let { title, children }: { title: string; children?: Snippet } = $props()
</script>

<div class="page-header">
	<h1>{title}</h1>
	{#if children}
		<div class="facts">
			{@render children()}
		</div>
	{/if}
</div>
