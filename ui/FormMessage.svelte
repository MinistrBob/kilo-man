<script lang="ts">
	// Сообщение формы (запись 007, раздел 4): панель по тону — «Сохранено» success, причина отказа policy
	// danger, 409 и неудача журнала warning. Опасное читается экраном сразу (alert), остальное — status.
	import type { Snippet } from 'svelte'
	import type { Tone } from './tones'

	let { tone, children }: { tone: Tone; children: Snippet } = $props()

	const role = $derived(tone === 'danger' ? 'alert' : 'status')
</script>

<div class="form-message form-message--{tone}" role={role}>
	{@render children()}
</div>
