<script lang="ts">
	// Полоса свежести (запись 007, раздел 3, пункт 5): сверка с GitHub — «пилюля» состояния: идёт (info),
	// не удалась (danger), сведения устарели — последние известные (warning); текст времени последней
	// успешной сверки и причина сбоя — рядом. Тексты — прежние (запись 005).
	import type { Sync } from './api'
	import { stamp, zeroTime } from './labels'
	import Pill from './Pill.svelte'

	let { sync }: { sync: Sync } = $props()
</script>

<p class="sync">
	{#if sync.Syncing}
		<Pill tone="info">Идёт сверка с GitHub</Pill>
	{:else if sync.Failure}
		<Pill tone="danger">Сверка с GitHub не удалась</Pill>
		<span>{sync.Failure.Cause} ({stamp(sync.Failure.At)})</span>
	{/if}
	{#if sync.LastOK === zeroTime}
		<span>Успешной сверки с GitHub ещё не было.</span>
	{:else}
		<span>Последняя успешная сверка с GitHub: {stamp(sync.LastOK)}</span>
	{/if}
	{#if sync.LastKnown}
		<Pill tone="warning">Сведения GitHub могут быть устаревшими</Pill>
		<span>стадия и SHA — последние известные.</span>
	{/if}
</p>
