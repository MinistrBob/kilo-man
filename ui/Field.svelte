<script lang="ts">
	// Поле (запись 007, раздел 4; запись 006, раздел 5, пункт 3): input для скаляра, textarea для объекта или
	// массива; рамка --border-strong, фон поверхности, кольцо фокуса; подпись <label for>, под полем —
	// описание и «пилюля» пометки действия. Значение — текст записи JSON, пустое поле — ключа в файле нет.
	// name — имя ключа: так поле приходит обработчику.
	import Pill from './Pill.svelte'
	import { actionTone } from './tones'

	let { name, label, value = $bindable(''), multiline = false, description = '', mark = '' }:
		{ name: string; label: string; value?: string; multiline?: boolean; description?: string; mark?: string } = $props()

	const id = $derived('field-' + name)
</script>

<div class="field">
	<label for={id}>{label}</label>
	{#if multiline}
		<textarea id={id} {name} bind:value rows="4" aria-describedby={description ? id + '-description' : undefined}></textarea>
	{:else}
		<input id={id} {name} bind:value placeholder="не задано" aria-describedby={description ? id + '-description' : undefined} />
	{/if}
	{#if description}
		<p class="field-description" id="{id}-description">{description}</p>
	{/if}
	{#if mark}
		<Pill tone={actionTone(mark)}>{mark}</Pill>
	{/if}
</div>
