<script lang="ts">
	// «Пилюля» (запись 007, раздел 3; запись 008, раздел 5, пункт 4): короткая метка с обязательным
	// текстом на скруглённом фоне. Тон задаёт смысл, форма — по тону (pillForm): заполненная, требующая
	// действия (мягкий фон, рамка, жирный текст) или контурная. Значок тона — по умолчанию, декоративный;
	// icon={false} — «пилюля» без значка (счётчики дерева).
	import Icon, { type IconName } from './Icon.svelte'
	import { pillForm, type Tone } from './tones'

	let {
		tone,
		icon = true,
		class: className = '',
		children,
	}: { tone: Tone; icon?: boolean; class?: string; children?: import('svelte').Snippet } = $props()

	const glyphs: Record<Tone, IconName> = {
		info: 'info',
		success: 'check-circle',
		warning: 'alert-triangle',
		danger: 'x-circle',
		neutral: 'minus-circle',
	}
</script>

<span class="pill pill--{pillForm(tone)} pill--{tone} {className}">
	{#if icon}
		<Icon name={glyphs[tone]} />
	{/if}
	{@render children?.()}
</span>
