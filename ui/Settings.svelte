<script lang="ts">
	// Страница настроек проекта и программы (запись 006, разделы 4–5; запись 008, задача 008-5): шапка — имя
	// проекта или «Настройки программы», путь и версия файла, «пилюля» состояния файла; таблица ключей —
	// значение в файле («не задано»), действующее значение с источником (проект) или вшитое и проекты
	// (программа), поле только у редактируемых ключей, ключ только чтение — значением и причиной, «пилюля»
	// пометки действия; «Окружение стенда» только чтением; предупреждения о последствиях; сообщение формы
	// над формой; журнал последних 20 записей без имени автора. Модель перечитывает App (раз в 20 секунд):
	// пока в форму вводят, поля и версия формы не трогаются — обновляются шапка и журнал.
	import type { DefaultsKey, DefaultsSettings, PolicyKey, ProjectSettings, SaveResult } from './api'
	import { save } from './api'
	import { actionTone, fileTone } from './tones'
	import { shortSHA, stamp } from './labels'
	import { projectAddress } from './addresses'
	import Card from './Card.svelte'
	import FormMessage from './FormMessage.svelte'
	import Field from './Field.svelte'
	import Icon from './Icon.svelte'
	import PageHeader from './PageHeader.svelte'
	import Pill from './Pill.svelte'
	import Button from './Button.svelte'

	let { settings, project = '', reload }: { settings: ProjectSettings | DefaultsSettings; project?: string; reload: () => void } = $props()

	type Key = PolicyKey | DefaultsKey
	type Message = { tone: 'success' | 'warning' | 'danger'; text: string; current?: Record<string, string> }

	/** multiline — ключи, значение которых объект или массив: поле — textarea. */
	const multiline = new Set(['checks', 'paths', 'admins', 'initiators'])
	const notSet = 'не задано'
	const changedOutsideText = 'Файл изменён вне панели либо панель его ещё не записывала'
	const policyNotice = 'Изменение политики заменяет открытые обращения этого ТП — владельца спросят заново, ждущие решения снимаются'
	const automationNotice = 'служба будет вести задачи этого ТП сама'
	const defaultsNotice = 'Обращения заменятся только у проектов с изменившимися действующими human.* или agent.*.'

	const program = $derived(project === '')
	const title = $derived(program ? 'Настройки программы' : project)
	const pageAddress = $derived(program ? '/settings' : projectAddress(project, '/settings'))
	const fileState = $derived(settings.State)
	const fileToneOf = $derived(fileTone(settings.Valid, 'Absent' in settings && settings.Absent))

	/** Форма: значения полей по ключу, версия файла, с которой открыта форма, и признак чистой формы.
	 * Значения заданы при создании: bind:value не терпит undefined. */
	// svelte-ignore state_referenced_locally
	let values = $state<Record<string, string>>(formOf(settings))
	// svelte-ignore state_referenced_locally
	let version = $state(settings.Version)
	let clean = $state(true)
	let message = $state<Message | null>(null)
	let sending = $state(false)
	/** agentOn — в поле agent.automation введено true: предупреждение о ведении задач службой. */
	const agentOn = $derived((values['agent.automation'] ?? '').trim() === 'true')

	/** fieldOf — текст поля: «не задано» и не прочитанное значение — пустое поле. */
	function fieldOf(key: Key): string {
		return key.InFile === notSet ? '' : key.InFile
	}

	/** formOf — значения полей редактируемых ключей модели: ключ всегда присутствует — пустое поле, когда
	 * в файле его нет либо он не прочитан; иначе bind:value получил бы undefined. */
	function formOf(model: ProjectSettings | DefaultsSettings): Record<string, string> {
		const next: Record<string, string> = {}
		for (const key of model.Keys) {
			if (key.Editable) {
				next[key.Name] = fieldOf(key)
			}
		}
		return next
	}

	/** populate заполняет форму моделью: значения редактируемых ключей и версию файла. */
	function populate(model: ProjectSettings | DefaultsSettings) {
		values = formOf(model)
		version = model.Version
	}

	// Чистая форма следует модели: перечитывание заменяет значения и версию на месте. Грязная — нет.
	$effect(() => {
		const model = settings
		if (clean) {
			populate(model)
		}
	})

	function onInput() {
		clean = false
	}

	function reset() {
		clean = true
		message = null
		populate(settings)
	}

	async function submit(event: SubmitEvent) {
		event.preventDefault()
		sending = true
		message = null
		const result: SaveResult = await save(pageAddress, { version, ...values })
		sending = false
		switch (result.kind) {
			case 'saved':
				message = { tone: 'success', text: 'Сохранено' }
				clean = true
				reload()
				return
			case 'refused':
				message = { tone: 'danger', text: causeOf(result.Cause, result.Project, result.Path) }
				return
			case 'conflict':
				version = result.Version
				values = { ...values, ...result.Values }
				message = { tone: 'warning', text: result.Message, current: result.Current }
				reload()
				return
			case 'replaced':
				message = { tone: 'warning', text: result.Message }
				reload()
				return
			case 'failed':
				message = { tone: 'danger', text: result.text || `Сервис ответил ${result.status}` }
		}
	}

	/** causeOf — причина отказа с файлом, к которому она относится, когда это не страница. */
	function causeOf(cause: string, target: string, path: string): string {
		if (target === '' || path === settings.Path) {
			return cause
		}
		return `${cause} — политика проекта ${target}: ${path}`
	}

	/** json — значение текстом записи JSON; null — тире, как «ключа не было». */
	function json(value: unknown): string {
		return value === null || value === undefined ? '—' : typeof value === 'string' ? `"${value}"` : JSON.stringify(value) ?? '—'
	}

	/** builtInOf — вшитое значение словами: у model его нет. */
	function builtInOf(key: DefaultsKey): string {
		return typeof key.BuiltIn === 'string' && key.BuiltIn === 'вшитого значения нет' ? key.BuiltIn : json(key.BuiltIn)
	}

	/** effectiveOf — действующее значение с источником: «"zai/glm" · defaults». */
	function effectiveOf(key: PolicyKey): string {
		return key.Effective ? `${json(key.Effective.Value)} · ${key.Effective.Source}` : '—'
	}

	const rows = $derived(settings.Keys as Key[])
	const unread = $derived(settings.Unread ?? [])
	const changes = $derived(settings.Changes ?? [])
	const stand = $derived('Stand' in settings ? settings.Stand : null)
</script>

<svelte:head>
	<title>kilo-man — настройки {title}</title>
</svelte:head>

<PageHeader title={title}>
	<span>Файл:</span>
	<code class="sha">{settings.Path}</code>
	<span>Версия:</span>
	<code class="sha">{settings.Version ? shortSHA(settings.Version) : '—'}</code>
	<Pill tone={fileToneOf}>{fileState}</Pill>
	{#if 'BecauseOfDefaults' in settings && settings.BecauseOfDefaults}
		<a href="/settings">Настройки программы</a>
	{/if}
</PageHeader>

{#if settings.State && !settings.Valid && fileState !== notSet}
	<FormMessage tone="danger"><p>{fileState}</p></FormMessage>
{/if}

{#if settings.Broken && !program}
	<FormMessage tone="danger"><p>Файл повреждён: не прочитан ни один ключ, обязательные ключи только чтение неоткуда взять — исправить файл на хосте.</p></FormMessage>
{/if}

{#if settings.ChangedOutside}
	<FormMessage tone="warning"><p>{changedOutsideText}</p></FormMessage>
{/if}

<form method="post" action={pageAddress} onsubmit={submit} oninput={onInput}>
	{#if message}
		<FormMessage tone={message.tone}>
			<p>{message.text}</p>
			{#if message.current}
				<ul class="current-values">
					{#each Object.entries(message.current) as [key, value] (key)}
						<li><code>{key}</code>: {value}</li>
					{/each}
				</ul>
			{/if}
		</FormMessage>
	{/if}

	<Card title="Ключи">
		<p class="note">Значение — текст записи JSON: скаляр одной строкой (<code>true</code>, <code>"main"</code>), объект или массив — несколькими. Пустое поле — ключа в файле нет. Форматирование файла, написанного оператором, при первом сохранении не сохраняется.</p>
		{#if unread.length > 0}
			<FormMessage tone="warning">
				<p>Не прочитанные ключи — при сохранении будут удалены: {unread.map((key) => key.Name).join(', ')}.</p>
			</FormMessage>
		{/if}
		<div class="scroll">
			<table class="keys">
				<thead>
					<tr><th scope="col">Ключ</th><th scope="col">В файле</th><th scope="col">{program ? 'Вшитое' : 'Действующее'}</th><th scope="col">Поле</th></tr>
				</thead>
				<tbody>
					{#each rows as key (key.Name)}
						<tr>
							<td><code class="sha">{key.Name}</code></td>
							<td>
								{#if key.InFile === notSet}
									<span class="muted">{notSet}</span>
								{:else if key.InFile === ''}
									—
								{:else}
									<code class="value">{key.InFile}</code>
								{/if}
							</td>
							<td>
								{#if 'Effective' in key}
									{effectiveOf(key)}
								{:else}
									Вшито: {builtInOf(key)}
									{#if key.Projects.length > 0}
										<br />Берут из умолчаний: {key.Projects.join(', ')} — изменение ключа заменит им обращения.
									{/if}
								{/if}
							</td>
							<td>
								{#if key.Editable}
									<Field name={key.Name} label={key.Name} bind:value={values[key.Name]} multiline={multiline.has(key.Name)}
										description={multiline.has(key.Name) ? 'Объект или массив — текст записи JSON, можно в несколько строк' : 'Скаляр — текст записи JSON одной строкой; пустое поле — ключа в файле нет'}
										mark={key.Action} />
								{:else}
									<span class="readonly">Только чтение.</span> {key.ReadOnly}
									<Pill tone={actionTone(key.Action)}>{key.Action}</Pill>
								{/if}
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
		<div class="actions">
			<Button type="submit" primary={true} disabled={sending}>Сохранить</Button>
			<Button onclick={reset} disabled={sending}>Сбросить</Button>
		</div>
	</Card>
</form>

{#if !program}
	<Card title="Последствия правки">
		<p>{policyNotice}</p>
		{#if agentOn}
			<p class="warning-text">При включении agent.automation {automationNotice}.</p>
		{/if}
	</Card>
{:else}
	<Card title="Последствия правки">
		<p>{defaultsNotice}</p>
	</Card>
{/if}

{#if stand}
	<Card title="Окружение стенда">
		{#if stand.State}
			<FormMessage tone="warning"><p>{stand.State}</p></FormMessage>
		{/if}
		{#if stand.Lines.length > 0}
			<div class="scroll">
				<table>
					<thead><tr><th scope="col">Переменная</th><th scope="col">Значение</th><th scope="col">Пометка</th></tr></thead>
					<tbody>
						{#each stand.Lines as line (line.Name)}
							<tr><td><code class="sha">{line.Name}</code></td><td><code class="value">{line.Value}</code></td><td>{line.Mark}{#if line.Note} {line.Note}{/if}</td></tr>
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
		<p class="note">Панель .env не редактирует.</p>
	</Card>
{/if}

<Card title="Журнал изменений">
	{#if changes.length > 0}
		<ol class="timeline">
			{#each changes as change (change.At + change.After)}
				<li>
					<span class="timeline-time">{stamp(change.At)}</span>
					<span class="timeline-meta"><code class="sha">{shortSHA(change.Before)}</code> → <code class="sha">{shortSHA(change.After)}</code></span>
					<span class="timeline-reason">
						{#each change.Changed ?? [] as changed (changed.Name)}
							<code>{changed.Name}</code>: {json(changed.Before)} → {json(changed.After)}{#if changed.Name !== change.Changed.at(-1)?.Name}; {/if}
						{/each}
					</span>
				</li>
			{/each}
		</ol>
	{:else}
		<p class="note">Записей ещё нет.</p>
	{/if}
	<p class="note">Имя автора записи — только в файле журнала settings-changes.jsonl; правка оператора на хосте в журнал не попадает.</p>
</Card>

{#if !program}
	<p class="note">
		<a class="external" href="https://github.com/{project}" target="_blank" rel="noopener noreferrer">Репозиторий {project} в GitHub <Icon name="external-link" /></a>
	</p>
{/if}
