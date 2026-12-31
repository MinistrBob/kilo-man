<script lang="ts">
	// Страница задач проекта и задач без проекта (запись 007, раздел 5, пункт 1; запись 008, задача 008-4):
	// шапка — заголовок, «пилюля» активной вехи, слоты и переключатель порядка; полоса свежести;
	// карточка «Текущие запуски»; вкладки фильтров вехи и стадии; таблица задач с линией состояния.
	// Массивы модель несёт в порядке, который задал сервис, — страница показывает их как есть.
	// project — имя проекта, как его пишет база; пустое — задачи без проекта. Ссылки наружу — в новом
	// окне (target="_blank" rel="noopener noreferrer").
	import type { Overview } from './api'
	import { milestoneTabs, orderTabs, stageTabs, tasksAddress } from './addresses'
	import { CallStateLabel, StageLabel, shortSHA, stamp } from './labels'
	import { callTone, stageTone } from './tones'
	import Card from './Card.svelte'
	import EmptyState from './EmptyState.svelte'
	import Icon from './Icon.svelte'
	import PageHeader from './PageHeader.svelte'
	import Pill from './Pill.svelte'
	import SyncBar from './SyncBar.svelte'
	import Table from './Table.svelte'
	import Tabs from './Tabs.svelte'

	let { overview, project }: { overview: Overview; project: string } = $props()

	const base = $derived(tasksAddress(project))
	const filter = $derived(overview.Filter)
	const order = $derived(orderTabs(base, filter))
	const milestones = $derived(milestoneTabs(base, filter, overview.Milestones))
	const stages = $derived(stageTabs(base, filter, overview.Nav.Stages))
	const heading = $derived(project ? 'Задачи — ' + project : 'Задачи без проекта')
	const title = $derived(project ? 'kilo-man — задачи — ' + project : 'kilo-man — задачи без проекта')
	const slots = $derived(`занято ${overview.Slots.Busy} из ${overview.Slots.Limit}, свободно ${overview.Slots.Free}`)
</script>

<svelte:head>
	<title>{title}</title>
</svelte:head>

<PageHeader title={heading}>
	<span>Активная веха:</span>
	<Pill tone="neutral">{overview.Milestone || 'не названа'}</Pill>
	<span>Слоты:</span>
	<Pill tone={overview.Slots.Free === 0 ? 'warning' : 'neutral'}>{slots}</Pill>
	<Tabs label="Порядок" tabs={order} />
</PageHeader>

<SyncBar sync={overview.Sync} />

<Card title="Текущие запуски">
	{#if overview.Runs.length > 0}
		<Table head={['Роль', 'Задача', 'Состояние', 'Начало']}>
			{#each overview.Runs as run (run.CallID)}
				<tr class="line line--{callTone(run.State)}">
					<td>{run.Role}</td>
					<td><a href="/tasks/{run.TaskID}">#{run.Number} {run.Title}</a></td>
					<td><Pill tone={callTone(run.State)}>{CallStateLabel(run.State)}</Pill></td>
					<td>{stamp(run.StartedAt)}</td>
				</tr>
			{/each}
		</Table>
	{:else}
		<EmptyState>Роли не запущены.</EmptyState>
	{/if}
</Card>

<Tabs label="Веха" name="Веха:" tabs={milestones} />
<Tabs label="Стадия" name="Стадия:" tabs={stages} />

{#if overview.Tasks.length > 0}
	<Table head={['Задача', 'Веха', 'Стадия', 'Изменение', 'PR', 'SHA']}>
		{#each overview.Tasks as task (task.TaskID)}
			<tr class="line line--{stageTone(task.Stage)}">
				<td><a href="/tasks/{task.TaskID}">#{task.Number} {task.Title}</a></td>
				<td>{task.Milestone || '—'}</td>
				<td><Pill tone={stageTone(task.Stage)}>{StageLabel(task.Stage)}</Pill></td>
				<td>{stamp(task.ChangedAt)}</td>
				<td>
					{#if task.Pull}
						<a class="external" href={task.PullURL} target="_blank" rel="noopener noreferrer">#{task.Pull} <Icon name="external-link" /></a>
					{:else}
						—
					{/if}
				</td>
				<td><code class="sha">{task.SHA ? shortSHA(task.SHA) : '—'}</code></td>
			</tr>
		{/each}
	</Table>
{:else}
	<EmptyState>По фильтру задач нет.</EmptyState>
{/if}

<p class="note">Решения владелец фиксирует в GitHub: панель только показывает сохранённое состояние.</p>
