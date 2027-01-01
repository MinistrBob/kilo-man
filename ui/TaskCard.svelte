<script lang="ts">
	// Карточка задачи (запись 007, раздел 5, пункт 2; запись 008, задача 008-4): крошки рисует App первой
	// строкой; шапка — заголовок, «пилюля» стадии с пометкой «последняя известная», причина ожидания; полоса
	// свежести; оглавление вкладками — только разделы, которые есть, фрагментами #…; сводка «метка — значение»;
	// заметные панели «Вопрос владельцу» (warning) и «Решение по исключению» (info), когда есть что показать;
	// CI «пилюлями»; запуски ролей таблицей; история — линией времени. Тексты — прежние (записи 005–007).
	import type { Card as CardModel } from './api'
	import { sectionsOf } from './addresses'
	import { CallStateLabel, StageLabel, StateLabel, stamp } from './labels'
	import { callTone, ciTone, stageTone } from './tones'
	import Card from './Card.svelte'
	import EmptyState from './EmptyState.svelte'
	import Icon from './Icon.svelte'
	import Notice from './Notice.svelte'
	import PageHeader from './PageHeader.svelte'
	import Pill from './Pill.svelte'
	import Props from './Props.svelte'
	import SyncBar from './SyncBar.svelte'
	import Table from './Table.svelte'
	import Tabs from './Tabs.svelte'
	import Timeline from './Timeline.svelte'

	let { card }: { card: CardModel } = $props()

	const contents = $derived(sectionsOf(card).map((section) => ({ label: section.title, href: '#' + section.id, active: false })))
	const closing = $derived(card.Question?.Kind === 'close_issue')
	const stash = $derived(card.Sync.LastKnown)
</script>

<svelte:head>
	<title>kilo-man — задача #{card.Number}</title>
</svelte:head>

<PageHeader title={`Задача #${card.Number}: ${card.Title}`}>
	<Pill tone={stageTone(card.Status)}>{StageLabel(card.Status)}</Pill>
	{#if stash}
		<Pill tone="warning">последняя известная</Pill>
	{/if}
	<span><span class="label">Причина:</span> {card.Reason || '—'}</span>
</PageHeader>

<SyncBar sync={card.Sync} />

<Tabs nav label="Оглавление" tabs={contents} />

<Card>
	<Props>
		<dt>Issue</dt>
		<dd><a class="external" href={card.URL} target="_blank" rel="noopener noreferrer">#{card.Number} в GitHub <Icon name="external-link" /></a></dd>
		<dt>Веха</dt>
		<dd>{card.Milestone || '—'}</dd>
		<dt>Проверяемый SHA</dt>
		<dd>
			{#if card.SHA}
				<code class="sha">{card.SHA}</code>
				{#if stash}
					<Pill tone="warning">последний известный</Pill>
				{/if}
			{:else}
				—
			{/if}
		</dd>
		{#if card.Pull}
			<dt>PR</dt>
			<dd>
				<a class="external" href={card.Pull.URL} target="_blank" rel="noopener noreferrer">#{card.Pull.Number} в GitHub <Icon name="external-link" /></a>
				({card.Pull.HeadBranch} → {card.Pull.BaseBranch})
			</dd>
			<dt>HEAD PR</dt>
			<dd><code class="sha">{card.Pull.HeadSHA}</code></dd>
		{/if}
		{#if card.MergeSHA}
			<dt>SHA после мержа</dt>
			<dd><code class="sha">{card.MergeSHA}</code> — коммит, попавший в {card.BaseBranch}</dd>
		{/if}
	</Props>
</Card>

{#if card.Question}
	<Notice id="question" tone="warning" title="Вопрос владельцу">
		<Props>
			<dt>Обращение</dt>
			<dd>#{card.Question.ID} ({card.Question.Kind})</dd>
			<dt>Причина</dt>
			<dd>{card.Question.Reason}</dd>
			<dt>Вопрос</dt>
			<dd>{card.Question.Question}</dd>
			<dt>Возможные решения</dt>
			<dd>
				{#each card.Question.Options ?? [] as option, index (index)}
					{#if index > 0}{'; '}{/if}<code>{option.action}</code> — {option.title}
				{/each}
			</dd>
			<dt>Версия объекта</dt>
			<dd><code class="sha">{card.Question.Version}</code></dd>
			<dt>Обсуждение</dt>
			<dd>
				<a class="external" href={card.Question.Discussion} target="_blank" rel="noopener noreferrer">
					{closing ? 'открыть issue в GitHub' : 'ответить в обсуждении GitHub'} <Icon name="external-link" />
				</a>
			</dd>
			{#if card.Question.Refusal}
				<dt>Ответ не принят</dt>
				<dd>{card.Question.Refusal}</dd>
			{/if}
		</Props>
		{#if closing}
			<p>Ответ — само закрытие issue как выполненной от учётной записи владельца проекта или его администратора; строка решения не нужна.</p>
		{:else}
			<p>Ответ — комментарий в обсуждении строкой вида <code class="sample">kilo-man decision: {card.Question.ID} approve &lt;версия объекта&gt;</code>.</p>
		{/if}
	</Notice>
{/if}

{#if card.Resolution || card.Attempts}
	<Notice id="resolution" tone="info" title="Решение по исключению">
		<Props>
			{#if card.Resolution}
				<dt>Источник решения</dt>
				<dd>
					{card.Resolution.Source}
					{#if card.Resolution.Link}
						· <a class="external" href={card.Resolution.Link} target="_blank" rel="noopener noreferrer">открыть в GitHub <Icon name="external-link" /></a>
					{/if}
				</dd>
			{/if}
			{#if card.Attempts}
				<dt>Оставшиеся попытки</dt>
				<dd>
					{card.Attempts.Left} из {card.Attempts.Repeats} (потрачено {card.Attempts.Spent}); следующий повтор не раньше {stamp(card.Attempts.DueAt)}{#if card.Attempts.Cause}; последний сбой: {card.Attempts.Cause}{/if}
				</dd>
			{/if}
		</Props>
	</Notice>
{/if}

<Card id="ci" title="CI">
	{#if card.Checks.length > 0}
		{#each card.Checks as seen, index (index)}
			<p class="observation">
				{seen.Event === 'pull_request' ? 'Ожидание CI в PR' : 'Ожидание CI в целевой ветке ' + seen.Branch}:
				<code class="sha">{seen.SHA}</code> — <Pill tone={ciTone(seen.State)}>{StateLabel(seen.State)}</Pill>
				(наблюдение {stamp(seen.ObservedAt)})
				{#if seen.ChecksURL}
					· <a class="external" href={seen.ChecksURL} target="_blank" rel="noopener noreferrer">проверки коммита в GitHub <Icon name="external-link" /></a>
				{/if}
			</p>
			<ul class="checks">
				{#each seen.Checks as check, at (at)}
					<li>
						{check.Name}: <Pill tone={ciTone(check.State)}>{StateLabel(check.State)}</Pill>
						{#if check.URL}
							· <a class="external" href={check.URL} target="_blank" rel="noopener noreferrer">задание CI <Icon name="external-link" /></a>
						{/if}
					</li>
				{/each}
			</ul>
		{/each}
	{:else}
		<EmptyState>Наблюдений CI ещё нет.</EmptyState>
	{/if}
</Card>

<Card id="calls" title="Запуски ролей">
	{#if card.Calls.length > 0}
		<Table head={['Роль', 'Состояние', 'Начало', 'Конец']}>
			{#each card.Calls as call (call.CallID)}
				<tr class="line line--{callTone(call.State)}">
					<td>{call.Role}</td>
					<td><Pill tone={callTone(call.State)}>{CallStateLabel(call.State)}</Pill></td>
					<td>{stamp(call.StartedAt)}</td>
					<td>{stamp(call.FinishedAt)}</td>
				</tr>
			{/each}
		</Table>
	{:else}
		<EmptyState>Вызовов ролей ещё не было.</EmptyState>
	{/if}
</Card>

<Card id="history" title="История">
	{#if card.Events.length > 0}
		<Timeline events={card.Events} />
	{:else}
		<EmptyState>Записей истории ещё нет.</EmptyState>
	{/if}
</Card>

<p class="note">Решения владелец фиксирует в GitHub: панель только показывает сохранённое состояние.</p>
