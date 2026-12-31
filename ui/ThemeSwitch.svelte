<script lang="ts">
	// Переключатель темы (запись 008, раздел 5, пункт 3): три варианта — «Тёмная», «Светлая», «Как в
	// системе»; каждый — кнопка с текстовой подписью и aria-pressed (true у выбранного). Доступен с
	// клавиатуры как нативные кнопки в порядке разметки.
	import { choices, chooseTheme, labels, theme } from './theme.svelte'
</script>

<div class="theme-switch" role="group" aria-label="Тема">
	{#each choices as choice (choice)}
		<button type="button" aria-pressed={theme.choice === choice} onclick={() => chooseTheme(choice)}>
			{labels[choice]}
		</button>
	{/each}
</div>
