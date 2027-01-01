import { expect, it } from 'vitest'
import type { Card } from './api'
import * as models from './fixtures'
import {
	cardCrumbs,
	cardAddress,
	filterLink,
	filterLinkOf,
	milestoneTabs,
	openAddress,
	orderTabs,
	parseRoute,
	projectAddress,
	projectOfCard,
	scopeFirst,
	sectionsOf,
	stageTabs,
	stateAddress,
	tasksAddress,
} from './addresses'

// Адреса фильтров — в порядке milestone, stage, sort, как filterLink сервера; адрес страницы читается
// при старте и при переходе (запись 008, раздел 3, пункт 7): прямая ссылка и закладка открывают ту же
// страницу. Вкладки фильтров и порядка, оглавление — производные модели (запись 008, раздел 3, пункт 4).
it('адреса фильтров: параметры в порядке milestone, stage, sort; пустые пропущены; порядок — только по номеру', () => {
	expect(filterLink('/tasks', 'M1', 'queue', 'number')).toBe('/tasks?milestone=M1&stage=queue&sort=number')
	expect(filterLink('/projects/example/tp/tasks', '', 'queue', 'number')).toBe('/projects/example/tp/tasks?stage=queue&sort=number')
	expect(filterLink('/projects/example/tp/tasks', 'M1', '', 'newest')).toBe('/projects/example/tp/tasks?milestone=M1')
	expect(filterLink('/projects/example/tp/tasks', '', '', 'newest')).toBe('/projects/example/tp/tasks')
	expect(filterLink('/tasks', '', '', '')).toBe('/tasks')
	// Значение кодируется как параметр запроса.
	expect(filterLink('/tasks', 'Веха 1', '', '')).toBe('/tasks?milestone=%D0%92%D0%B5%D1%85%D0%B0%201')
	expect(filterLinkOf('/tasks', { Milestone: 'M1', Stage: '', Sort: 'number' })).toBe('/tasks?milestone=M1&sort=number')
})

it('адреса страниц и моделей проекта: имя из базы, две части имени — два сегмента', () => {
	expect(projectAddress('example/tp', '/tasks')).toBe('/projects/example/tp/tasks')
	expect(projectAddress('example/tp', '/settings')).toBe('/projects/example/tp/settings')
	expect(projectAddress('MinistrBob/kilo-man', '/state.json')).toBe('/projects/MinistrBob/kilo-man/state.json')
	// Части имени экранируются порознь: пробел и знак — кодом.
	expect(projectAddress('a/b', '/tasks')).toBe('/projects/a/b/tasks')
	expect(projectAddress('ex ample/tp+x', '/tasks')).toBe('/projects/ex%20ample/tp%2Bx/tasks')
	expect(tasksAddress('example/tp')).toBe('/projects/example/tp/tasks')
	expect(tasksAddress('')).toBe('/tasks')
	expect(stateAddress('')).toBe('/tasks/state.json')
	expect(cardAddress(15)).toBe('/tasks/15')
})

it('адрес страницы читается при старте: путь и параметры', () => {
	const direct = parseRoute('/tasks/15')
	expect(direct.page).toEqual({ kind: 'card', id: 15 })
	expect(direct.filter).toEqual({ Milestone: '', Stage: '', Sort: 'newest' })

	// Закладка после 308: /?milestone=M1&stage=queue&sort=number → задачи первого проекта с параметрами.
	const bookmark = parseRoute('/projects/MinistrBob/kilo-man/tasks', '?milestone=M1&stage=queue&sort=number')
	expect(bookmark.page).toEqual({ kind: 'tasks', project: 'MinistrBob/kilo-man' })
	expect(bookmark.filter).toEqual({ Milestone: 'M1', Stage: 'queue', Sort: 'number' })
	expect(parseRoute('/', '?milestone=M1&stage=queue&sort=number').filter).toEqual(bookmark.filter)

	expect(parseRoute('/tasks').page).toEqual({ kind: 'tasks', project: '' })
	expect(parseRoute('/tasks/', '?sort=other').filter).toEqual({ Milestone: '', Stage: '', Sort: 'newest' })
	expect(parseRoute('/projects/example/tp/settings').page).toEqual({ kind: 'settings', project: 'example/tp' })
	expect(parseRoute('/projects/EXAMPLE/TP/tasks').page).toEqual({ kind: 'tasks', project: 'EXAMPLE/TP' })
	expect(parseRoute('/settings').page).toEqual({ kind: 'settings', project: '' })
	expect(parseRoute('/projects/new').page).toEqual({ kind: 'new-project' })
	expect(parseRoute('/').page).toEqual({ kind: 'home' })
	expect(parseRoute('/tasks/abc').page).toEqual({ kind: 'unknown' })
	expect(parseRoute('/nowhere').page).toEqual({ kind: 'unknown' })
})

it('открытый пункт дерева: ровно один по адресу страницы, кроме /projects/new и корня без набора', () => {
	const { tree } = models
	const at = (path: string, search = '') => parseRoute(path, search)
	// Страница задач проекта и карточка его задачи — «Задачи» проекта.
	expect(openAddress(at('/projects/example/tp/tasks'), tree, null)).toBe('/projects/example/tp/tasks')
	expect(openAddress(at('/projects/example/tp/tasks', '?milestone=M1&sort=number'), tree, null)).toBe('/projects/example/tp/tasks')
	expect(openAddress(at('/tasks/1'), tree, models.card)).toBe('/projects/example/tp/tasks')
	// Регистр имени в адресе не важен — пункт строится по имени из базы.
	expect(openAddress(at('/projects/EXAMPLE/tp/tasks'), tree, null)).toBe('/projects/example/tp/tasks')
	// Первый проект, задачи без проекта и их карточка, настройки.
	expect(openAddress(at('/projects/MinistrBob/kilo-man/tasks'), tree, null)).toBe('/projects/MinistrBob/kilo-man/tasks')
	expect(openAddress(at('/tasks'), tree, null)).toBe('/tasks')
	expect(openAddress(at('/projects/example/tp/settings'), tree, null)).toBe('/projects/example/tp/settings')
	expect(openAddress(at('/settings'), tree, null)).toBe('/settings')
	// Вне дерева: заглушка нового проекта и корень — ни одного.
	expect(openAddress(at('/projects/new'), tree, null)).toBe('')
	expect(openAddress(at('/'), tree, null)).toBe('')
	expect(openAddress(at('/nowhere'), tree, null)).toBe('')
	// Карточка, модель которой ещё не прочитана, ничего не отмечает.
	expect(openAddress(at('/tasks/1'), tree, null)).toBe('')
})

it('набор задачи карточки выводится из ссылки её issue по дереву; задача чужого репозитория — без проекта', () => {
	const { tree } = models
	expect(projectOfCard(models.card, tree)).toBe('example/tp')
	const loose = { ...models.card, TaskID: 6, Number: 7, URL: 'https://github.com/stranger/repo/issues/7' }
	expect(projectOfCard(loose, tree)).toBe('')
	expect(projectOfCard({ ...loose, URL: '' }, tree)).toBe('')
	expect(openAddress(parseRoute('/tasks/6'), tree, loose)).toBe('/tasks')
})

it('крошки карточки: «Задачи › #<номер> <название>», первое звено — на задачи проекта задачи', () => {
	// Задача example/tp — «Задачи» её проекта.
	expect(cardCrumbs(models.card, models.tree)).toEqual([
		{ label: 'Задачи', href: '/projects/example/tp/tasks' },
		{ label: `#15 ${models.card.Title}` },
	])
	// Задача без проекта — «Задачи» без проекта.
	const loose = { ...models.card, TaskID: 6, Number: 7, URL: 'https://github.com/stranger/repo/issues/7' }
	expect(cardCrumbs(loose, models.tree)[0]).toEqual({ label: 'Задачи', href: '/tasks' })
})

it('корень ведёт на первый по имени проект, иначе — на задачи без проекта, когда они есть', () => {
	expect(scopeFirst(models.tree)).toEqual({ project: 'MinistrBob/kilo-man', ok: true })
	expect(scopeFirst({ Projects: [], Loose: 4, Project: '' })).toEqual({ project: '', ok: true })
	expect(scopeFirst(models.emptyTree)).toEqual({ project: '', ok: false })
})

const tpTasks = '/projects/example/tp/tasks'

it('переключатель порядка — две вкладки с прежними адресами и текстами; активная — по порядку фильтра', () => {
	// По умолчанию (свежие сверху): «Сначала новые» активна, «По номеру» несёт sort=number.
	expect(orderTabs(tpTasks, { Milestone: '', Stage: '', Sort: 'newest' })).toEqual([
		{ label: 'По номеру', href: tpTasks + '?sort=number', active: false },
		{ label: 'Сначала новые', href: tpTasks, active: true },
	])
	// По номеру: активна «По номеру», «Сначала новые» — адрес без sort.
	expect(orderTabs(tpTasks, { Milestone: 'M1', Stage: 'queue', Sort: 'number' })).toEqual([
		{ label: 'По номеру', href: tpTasks + '?milestone=M1&stage=queue&sort=number', active: true },
		{ label: 'Сначала новые', href: tpTasks + '?milestone=M1&stage=queue', active: false },
	])
	// Задачи без проекта стоят на /tasks.
	expect(orderTabs('/tasks', { Milestone: '', Stage: '', Sort: 'number' })[1]).toEqual({
		label: 'Сначала новые', href: '/tasks', active: false,
	})
})

it('вкладки вехи: «Все вехи» и вехи набора, сохраняют стадию и порядок; активная — по фильтру', () => {
	expect(milestoneTabs(tpTasks, { Milestone: 'M1', Stage: 'target-ci', Sort: 'number' }, ['M1'])).toEqual([
		{ label: 'Все вехи', href: tpTasks + '?stage=target-ci&sort=number', active: false },
		{ label: 'M1', href: tpTasks + '?milestone=M1&stage=target-ci&sort=number', active: true },
	])
	expect(milestoneTabs(tpTasks, { Milestone: '', Stage: '', Sort: 'newest' }, ['M1', 'M2'])).toEqual([
		{ label: 'Все вехи', href: tpTasks, active: true },
		{ label: 'M1', href: tpTasks + '?milestone=M1', active: false },
		{ label: 'M2', href: tpTasks + '?milestone=M2', active: false },
	])
})

it('вкладки стадии: «Все стадии» и пятнадцать пунктов в порядке модели с подписями таблицы; сохраняют веху и порядок', () => {
	const tabs = stageTabs(tpTasks, { Milestone: 'M1', Stage: 'target-ci', Sort: 'newest' }, models.overview.Nav.Stages)
	expect(tabs.map((tab) => tab.label)).toEqual(['Все стадии', 'Очередь', 'Выполнение', 'Ожидание PR',
		'Ожидание CI в PR', 'Ожидание ревью', 'На ревью', 'Доработка', 'Ревью пройдено, ожидание мержа',
		'Ожидание решения владельца', 'Ожидание CI в целевой ветке', 'Ожидание закрытия issue',
		'Завершена без успеха', 'Отменена', 'Завершено', 'Завершено координатором'])
	expect(tabs[1]).toEqual({ label: 'Очередь', href: tpTasks + '?milestone=M1&stage=queue', active: false })
	expect(tabs[10]).toEqual({ label: 'Ожидание CI в целевой ветке', href: tpTasks + '?milestone=M1&stage=target-ci', active: true })
	expect(tabs.filter((tab) => tab.active)).toHaveLength(1)
	// Без стадии активна связка «Все стадии».
	expect(stageTabs('/tasks', { Milestone: '', Stage: '', Sort: 'number' }, models.overview.Nav.Stages)[0])
		.toEqual({ label: 'Все стадии', href: '/tasks?sort=number', active: true })
})

it('оглавление: только существующие разделы, порядок #question, #resolution, #ci, #calls, #history', () => {
	const ids = (card: Card) => sectionsOf(card).map((section) => '#' + section.id)
	// Без вопроса и исключения — CI, запуски ролей и история.
	expect(ids(models.card)).toEqual(['#ci', '#calls', '#history'])
	// С вопросом — «Вопрос владельцу» первым; источник решения — пока попытка ждёт.
	const question = { ...models.card, Question: { ID: 1, Kind: 'exception', Reason: 'причина', Question: 'вопрос',
		Options: [], Version: 'v1', Discussion: 'https://github.com/example/tp/issues/17', PolicyVersion: 'p', Refusal: '',
		CreatedAt: '2026-12-17T09:00:00Z' } }
	expect(ids(question)).toEqual(['#question', '#ci', '#calls', '#history'])
	// С источником решения и счётом повторов — «Решение по исключению» после вопроса.
	const resolution = { Source: 'ожидание решения владельца: обращение #1, политика p', Link: '' }
	expect(ids({ ...question, Resolution: resolution })).toEqual(['#question', '#resolution', '#ci', '#calls', '#history'])
	// Попытка, завершённая без успеха: вопроса нет, решение и счёт повторов остаются.
	const ended = { ...models.card, Question: null, Resolution: { Source: 'решение КМ по правилу human.exception = false политики ТП', Link: '' },
		Attempts: { Spent: 1, Repeats: 3, Left: 2, DueAt: '2026-12-17T09:30:00Z', Cause: 'сбой' } }
	expect(ids(ended)).toEqual(['#resolution', '#ci', '#calls', '#history'])
	expect(sectionsOf(ended).map((section) => section.title))
		.toEqual(['Решение по исключению', 'CI', 'Запуски ролей', 'История'])
})
