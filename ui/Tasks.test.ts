import { render, screen, within } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import type { Overview } from './api'
import * as models from './fixtures'
import Tasks from './Tasks.svelte'

// Список задач (запись 007, раздел 5, пункт 1; запись 008, задача M2-54; прежде — TestListPage… в Go):
// h1 «Задачи — <owner/name>» или «Задачи без проекта»; «пилюля» активной вехи (neutral); слоты «занято N из M,
// свободно K» (при K = 0 — warning); переключатель порядка — две вкладки с прежними адресами и текстами;
// вкладки вехи и стадии — ряд ссылок, активная aria-current="true"; полоса свежести; «Текущие запуски» или
// «Роли не запущены.»; таблица с линией состояния 3px и «пилюлей» StageLabel, SHA моноширинным; пустое
// состояние «По фильтру задач нет.». Массивы показываются как есть — порядок задаёт сервис.
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''
const classes = (element: Element) => element.className.trim().split(/\s+/).join(' ')
const tpTasks = '/projects/example/tp/tasks'

/** tabs — вкладки ряда: [текст, адрес | null (активная)]. */
function tabs(container: HTMLElement, label: string): [string, string | null][] {
	const group = container.querySelector(`[aria-label="${label}"]`) as HTMLElement
	return [...group.querySelectorAll('.tab')].map((tab) => [text(tab), tab.getAttribute('href')])
}

function renderTasks(overview: Overview, project: string) {
	const rendered = render(Tasks, { overview, project })
	return { container: rendered.container as HTMLElement, unmount: rendered.unmount }
}

it('шапка: заголовок проекта, «пилюля» активной вехи, слоты с warning при заполненных', () => {
	const { container } = renderTasks(models.overview, 'example/tp')
	const header = container.querySelector('.page-header') as HTMLElement
	expect(header.querySelector('h1')?.textContent).toBe('Задачи — example/tp')
	const facts = header.querySelector('.facts') as HTMLElement
	expect(text(facts)).toContain('Активная веха: M1')
	expect(text(facts)).toContain('Слоты: занято 3 из 3, свободно 0')
	const pills = [...facts.querySelectorAll('.pill')]
	expect(pills.map(text)).toEqual(['M1', 'занято 3 из 3, свободно 0'])
	expect(pills[0].classList.contains('pill--neutral')).toBe(true)
	// Свободных слотов нет — «пилюля» warning; иначе neutral.
	expect(pills[1].classList.contains('pill--warning')).toBe(true)
	expect(document.title).toBe('kilo-man — задачи — example/tp')
})

it('задачи без проекта: заголовок «Задачи без проекта», веха «не названа» тем же тоном, ссылки стоят на /tasks', () => {
	const { container } = renderTasks(models.looseOverview, '')
	const facts = container.querySelector('.facts') as HTMLElement
	expect(container.querySelector('h1')?.textContent).toBe('Задачи без проекта')
	expect(text(facts)).toContain('Активная веха: не названа')
	const milestone = facts.querySelector('.pill') as HTMLElement
	expect(text(milestone)).toBe('не названа')
	expect(milestone.classList.contains('pill--neutral')).toBe(true)
	expect(tabs(container, 'Порядок').map(([, href]) => href)).toEqual(['/tasks?sort=number', null])
	expect(document.title).toBe('kilo-man — задачи без проекта')
})

it('слоты со свободными — «пилюля» neutral', () => {
	const { container, unmount } = renderTasks(models.emptyOverview, 'example/tp')
	const pills = [...container.querySelectorAll('.facts .pill')]
	expect(text(pills[1])).toBe('занято 2 из 3, свободно 1')
	expect(pills[1].classList.contains('pill--neutral')).toBe(true)
	unmount()
})

it('статус попытки apart от стадии (#251): отменённая — «Отменена» neutral, завершённая координатором — «Завершено координатором» success', () => {
	const base = models.overview.Tasks[1]
	const overview: Overview = { ...models.overview, Tasks: [
		{ ...base, TaskID: 7, Number: 19, Milestone: '', Stage: 'unsuccessful', Status: 'cancelled', Reason: 'задача отменена: issue #19 закрыта как отменённая (not planned) вне службы' },
		{ ...base, TaskID: 8, Number: 20, Milestone: '', Stage: 'done', Status: 'done-by-coordinator', Reason: 'завершено координатором: PR #38 слит вне службы' },
		{ ...base, TaskID: 9, Number: 21, Milestone: '', Stage: 'unsuccessful', Status: 'unsuccessful', Reason: 'прекращено по решению' },
	] }
	const { container, unmount } = renderTasks(overview, 'example/tp')
	const pill = (element: Element | null | undefined) => ({ text: text(element), class: element ? classes(element) : '' })
	// Ряды таблицы задач несут SHA; ряды текущих запусков — нет.
	const rows = [...container.querySelectorAll('tr.line')].filter((row) => row.querySelector('code.sha'))
	expect(rows.map((row) => pill(row.querySelector('.pill')))).toEqual([
		{ text: 'Отменена', class: 'pill pill--outline pill--neutral' },
		{ text: 'Завершено координатором', class: 'pill pill--filled pill--success' },
		{ text: 'Завершена без успеха', class: 'pill pill--action pill--danger' },
	])
	unmount()
})

it('переключатель порядка — две вкладки: по умолчанию активна «Сначала новые», «По номеру» ведёт на sort=number', () => {
	const newest = renderTasks({ ...models.overview, Filter: { Milestone: 'M1', Stage: '', Sort: 'newest' } }, 'example/tp')
	expect(tabs(newest.container, 'Порядок')).toEqual([
		['По номеру', tpTasks + '?milestone=M1&sort=number'],
		['Сначала новые', null],
	])
	const active = newest.container.querySelector('[aria-label="Порядок"] .tab[aria-current="true"]') as HTMLElement
	expect(active.tagName).toBe('SPAN')
	expect(active.getAttribute('aria-current')).toBe('true')
	newest.unmount()
	// По номеру: активна «По номеру», «Сначала новые» — адрес без sort, фильтры сохранены.
	const byNumber = renderTasks({ ...models.overview, Filter: { Milestone: 'M1', Stage: 'queue', Sort: 'number' } }, 'example/tp')
	expect(tabs(byNumber.container, 'Порядок')).toEqual([
		['По номеру', null],
		['Сначала новые', tpTasks + '?milestone=M1&stage=queue'],
	])
})

it('вкладки вехи и стадии — ряды ссылок: активная aria-current="true" без адреса, неактивные с адресом; порядок параметров milestone, stage, sort', () => {
	const { container, unmount } = renderTasks({ ...models.overview, Filter: { Milestone: 'M1', Stage: 'target-ci', Sort: 'number' } }, 'example/tp')
	expect(tabs(container, 'Веха')).toEqual([
		['Все вехи', tpTasks + '?stage=target-ci&sort=number'],
		['M1', null],
	])
	const stages = tabs(container, 'Стадия')
	expect(stages).toHaveLength(16)
	expect(stages.slice(0, 3)).toEqual([
		['Все стадии', tpTasks + '?milestone=M1&sort=number'],
		['Очередь', tpTasks + '?milestone=M1&stage=queue&sort=number'],
		['Выполнение', tpTasks + '?milestone=M1&stage=developing&sort=number'],
	])
	expect(stages[10]).toEqual(['Ожидание CI в целевой ветке', null])
	expect(stages.slice(11).map(([label]) => label)).toEqual(['Ожидание закрытия issue', 'Завершена без успеха',
		'Отменена', 'Завершено', 'Завершено координатором'])
	// Видимые подписи рядов — прежние.
	expect(text(container.querySelector('[aria-label="Веха"] .tabs-name'))).toBe('Веха:')
	expect(text(container.querySelector('[aria-label="Стадия"] .tabs-name'))).toBe('Стадия:')
	// Ровно одна активная вкладка в каждом ряду.
	for (const label of ['Порядок', 'Веха', 'Стадия']) {
		const group = container.querySelector(`[aria-label="${label}"]`) as HTMLElement
		expect(group.querySelectorAll('[aria-current="true"]'), label).toHaveLength(1)
		expect(group.querySelectorAll('a.tab:not([href])'), label).toHaveLength(0)
	}
	unmount()
})

it('текущие запуски — таблица с линией состояния тона запуска и «пилюлей» состояния; ссылки на задачи', () => {
	const { container, unmount } = renderTasks(models.overview, 'example/tp')
	const card = [...container.querySelectorAll('.card')].find((element) => element.querySelector('h2')?.textContent === 'Текущие запуски') as HTMLElement
	const rows = [...card.querySelectorAll('tbody tr')]
	expect(rows).toHaveLength(1)
	expect(rows[0].className).toBe('line line--info')
	expect([...rows[0].querySelectorAll('td')].map(text)).toEqual(['reviewer', `#15 ${models.card.Title}`, 'работает', '2026-12-26 10:20:00 UTC'])
	expect(rows[0].querySelector('a')?.getAttribute('href')).toBe('/tasks/1')
	expect(classes(rows[0].querySelector('.pill') as HTMLElement)).toBe('pill pill--outline pill--info')
	// Заголовки — прежние.
	expect([...card.querySelectorAll('th')].map(text)).toEqual(['Роль', 'Задача', 'Состояние', 'Начало'])
	unmount()
})

it('без запусков — пустое состояние «Роли не запущены.», таблицы нет', () => {
	const { container, unmount } = renderTasks(models.looseOverview, '')
	const card = [...container.querySelectorAll('.card')].find((element) => element.querySelector('h2')?.textContent === 'Текущие запуски') as HTMLElement
	expect(text(card.querySelector('.empty'))).toBe('Роли не запущены.')
	expect(card.querySelector('table')).toBeNull()
	unmount()
})

it('таблица задач: строки в порядке модели с линией состояния своей стадии, «пилюля» StageLabel, PR ссылкой наружу, SHA моноширинным', () => {
	const { container, unmount } = renderTasks(models.overview, 'example/tp')
	const tables = [...container.querySelectorAll('table')]
	const rows = [...tables[1].querySelectorAll('tbody tr')]
	expect(rows.map((row) => row.querySelector('a')?.getAttribute('href')))
		.toEqual(['/tasks/5', '/tasks/1', '/tasks/2', '/tasks/3', '/tasks/4'])
	expect([...tables[1].querySelectorAll('th')].map(text)).toEqual(['Задача', 'Веха', 'Стадия', 'Изменение', 'PR', 'SHA'])
	// Задача 7 — очередь: neutral, без вехи, PR и SHA — тире.
	expect(rows[0].className).toBe('line line--neutral')
	expect([...rows[0].querySelectorAll('td')].map(text)).toEqual(['#7 Задача 7 ТП', '—', 'Очередь', '—', '—', '—'])
	// Задача 15 — ожидание CI в PR: info; название с разметкой показано текстом.
	expect(rows[1].className).toBe('line line--info')
	expect(rows[1].querySelector('td')?.textContent).toBe('#15 ' + models.card.Title)
	expect(container.querySelector('script:not([src])')).toBeNull()
	expect(rows[1].querySelector('td .pill')?.textContent?.trim()).toBe('Ожидание CI в PR')
	expect(classes(rows[1].querySelector('td .pill') as HTMLElement)).toBe('pill pill--outline pill--info')
	expect(rows[1].querySelectorAll('td')[3].textContent).toBe('2026-12-26 10:15:00 UTC')
	const pull = rows[1].querySelector('a.external') as HTMLAnchorElement
	expect(pull.getAttribute('href')).toBe('https://github.com/example/tp/pull/35')
	expect(pull.getAttribute('target')).toBe('_blank')
	expect(pull.getAttribute('rel')).toBe('noopener noreferrer')
	expect(text(pull)).toBe('#35')
	expect(pull.querySelector('svg[aria-hidden="true"]')).not.toBeNull()
	expect(rows[1].querySelector('code.sha')?.textContent).toBe('bbbb000')
	expect(rows[1].querySelector('code.sha')?.className).toBe('sha')
	// В каждой строке — линия состояния и ровно одна «пилюля» стадии.
	for (const row of rows) {
		expect(row.className).toMatch(/^line line--(info|success|warning|danger|neutral)$/)
		expect(row.querySelectorAll('.pill')).toHaveLength(1)
	}
	// Пометки «последняя известная» у строк нет — они на карточке.
	expect(text(container)).not.toContain('последняя известная')
	expect(text(container)).toContain('Решения владелец фиксирует в GitHub: панель только показывает сохранённое состояние.')
	unmount()
})

it('пустой список — пустое состояние «По фильтру задач нет.» вместо таблицы', () => {
	const { container, unmount } = renderTasks(models.emptyOverview, 'example/tp')
	const tables = [...container.querySelectorAll('table')]
	expect(tables).toHaveLength(0)
	const empties = [...container.querySelectorAll('.empty')].map(text)
	expect(empties).toEqual(['Роли не запущены.', 'По фильтру задач нет.'])
	unmount()
})

it('полоса свежести — на странице под шапкой; каждая «пилюля» с текстом; значки декоративны', () => {
	const { container, unmount } = renderTasks(models.overview, 'example/tp')
	const sync = container.querySelector('.sync') as HTMLElement
	expect(sync).not.toBeNull()
	expect((container.querySelector('.page-header') as HTMLElement).compareDocumentPosition(sync) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
	for (const pill of container.querySelectorAll('.pill')) {
		expect(text(pill)).not.toBe('')
	}
	for (const icon of container.querySelectorAll('svg')) {
		expect(icon.getAttribute('aria-hidden')).toBe('true')
	}
	expect(screen.queryByRole('img')).toBeNull()
	unmount()
})

it('вкладки — обычные <a href> той же страницы: закладка и открытие в новой вкладке работают', () => {
	const { container, unmount } = renderTasks(models.overview, 'example/tp')
	// Фикстура: порядок по номеру, фильтры сняты — адрес вкладки сохраняет порядок.
	const stage = within(container.querySelector('[aria-label="Стадия"]') as HTMLElement).getByRole('link', { name: 'Ожидание решения владельца' })
	expect(stage.getAttribute('href')).toBe(tpTasks + '?stage=needs-human&sort=number')
	expect(stage.tagName).toBe('A')
	expect(stage.getAttribute('target')).toBeNull()
	unmount()
})
