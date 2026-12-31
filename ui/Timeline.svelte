<script lang="ts">
	// Линия времени (запись 007, раздел 4): записи истории — элементы <ol> у вертикальной линии; у записи —
	// время, «пилюля» стадии её тоном, «пилюля» вида записи (neutral, без скобок: прерывание, продолжение,
	// решение владельца), причина, SHA моноширинным (короткий, 7 знаков) и роль. Прежние строки истории
	// сохраняются — те же пять сведений; таблицы в истории нет.
	import type { Event } from './api'
	import { KindLabel, StageLabel, shortSHA, stamp } from './labels'
	import { stageTone } from './tones'
	import Pill from './Pill.svelte'

	let { events }: { events: readonly Event[] } = $props()
</script>

<ol class="timeline">
	{#each events as event (event.ID)}
		<li>
			<span class="timeline-time">{stamp(event.CreatedAt)}</span>
			<span class="timeline-state">
				{#if event.Stage}
					<Pill tone={stageTone(event.Stage)}>{StageLabel(event.Stage)}</Pill>
				{/if}
				{#if event.Kind}
					<Pill tone="neutral">{KindLabel(event.Kind)}</Pill>
				{/if}
			</span>
			<span class="timeline-reason">{event.Reason}</span>
			<span class="timeline-meta">
				<code class="sha">{event.SHA ? shortSHA(event.SHA) : '—'}</code>
				{#if event.Role}
					<span>{event.Role}</span>
				{/if}
			</span>
		</li>
	{/each}
</ol>
