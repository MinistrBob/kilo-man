<script lang="ts">
	// Кнопка (запись 007, раздел 4): основная — фон акцента, текст --on-accent; вторичная — контур. Всякая
	// кнопка несёт type: submit — основная кнопка формы, button — прочие. Атрибуты события и остальные
	// passes через rest.
	import type { Snippet } from 'svelte'

	let { primary = false, type = 'button', disabled = false, children, ...rest }:
		{ primary?: boolean; type?: 'submit' | 'button'; disabled?: boolean; children?: Snippet; [key: string]: unknown } = $props()
</script>

<button class={primary ? 'button button--primary' : 'button'} {type} {disabled} {...rest}>{@render children?.()}</button>
